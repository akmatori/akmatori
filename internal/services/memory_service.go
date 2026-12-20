package services

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/akmatori/akmatori/internal/database"
	"gopkg.in/yaml.v3"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// MemoryService manages cross-incident memory CRUD and on-disk synchronization.
// PostgreSQL is the source of truth; files mirror to
// /akmatori/memory/<scope>/<name>.md plus a per-scope MEMORY.md manifest.
type MemoryService struct {
	db        *gorm.DB
	memoryDir string
	syncMu    sync.Mutex
}

// NewMemoryService creates a new memory service rooted at <dataDir>/memory.
func NewMemoryService(dataDir string) *MemoryService {
	dir := filepath.Join(dataDir, "memory")
	if err := os.MkdirAll(dir, 0755); err != nil {
		slog.Warn("failed to create memory directory", "dir", dir, "err", err)
	}
	return &MemoryService{
		db:        database.GetDB(),
		memoryDir: dir,
	}
}

// MemoryDir returns the root memory directory (used by tests and the gateway tool).
func (s *MemoryService) MemoryDir() string {
	return s.memoryDir
}

// CreateMemory inserts a new memory and syncs files. Caller-supplied
// IncidentUUID and CreatedBy are passed through verbatim.
func (s *MemoryService) CreateMemory(m *database.Memory) (*database.Memory, error) {
	if err := s.validate(m); err != nil {
		return nil, err
	}
	m.Scope = strings.TrimSpace(m.Scope)
	m.Name = strings.TrimSpace(m.Name)
	if err := s.db.Create(m).Error; err != nil {
		return nil, fmt.Errorf("failed to create memory: %w", err)
	}
	if err := s.SyncMemoryFiles(); err != nil {
		return nil, fmt.Errorf("memory created but file sync failed: %w", err)
	}
	return m, nil
}

// memoryUniqueNameTries bounds the -2, -3, … suffixes CreateWithUniqueName
// tries before it gives up.
const memoryUniqueNameTries = 20

// CreateWithUniqueName creates m like CreateMemory, but when (scope, name) is
// taken it appends -2, -3, … instead of overwriting the existing memory. Used
// for operator text, where a generated name can match an unrelated memory.
func (s *MemoryService) CreateWithUniqueName(m *database.Memory) (*database.Memory, error) {
	base := strings.TrimSpace(m.Name)
	for i := 1; i <= memoryUniqueNameTries; i++ {
		name := base
		if i > 1 {
			suffix := fmt.Sprintf("-%d", i)
			if len(name)+len(suffix) > MemoryNameMaxLen {
				name = strings.TrimRight(name[:MemoryNameMaxLen-len(suffix)], "-")
			}
			name += suffix
		}
		var count int64
		if err := s.db.Model(&database.Memory{}).Where("scope = ? AND name = ?", strings.TrimSpace(m.Scope), name).Count(&count).Error; err != nil {
			return nil, fmt.Errorf("failed to check memory name: %w", err)
		}
		if count == 0 {
			m.Name = name
			return s.CreateMemory(m)
		}
	}
	return nil, fmt.Errorf("no free memory name for %q after %d tries", base, memoryUniqueNameTries)
}

// UpdateMemory mutates an existing memory by ID. All fields use the same
// "empty = leave unchanged" convention so that PUT /api/memories/{id} can
// supply only the fields the caller actually wants to change. Without this
// guard a partial PUT (e.g. just {"type":"feedback"}) would clobber the
// existing Description with "" and fail validation. The body is the one
// field that may legitimately be empty, so setBody=true replaces it even
// with "" (the API sets it when the request carries a "body" key); the
// same holds for the evidence note (set.EvidenceNote).
func (s *MemoryService) UpdateMemory(id uint, m *database.Memory, set MemoryUpdateSet) (*database.Memory, error) {
	var existing database.Memory
	if err := s.db.First(&existing, id).Error; err != nil {
		return nil, errMemoryNotFound
	}
	merged := existing
	if m.Scope != "" {
		merged.Scope = strings.TrimSpace(m.Scope)
	}
	if m.Type != "" {
		merged.Type = m.Type
	}
	if m.Name != "" {
		merged.Name = strings.TrimSpace(m.Name)
	}
	if m.Description != "" {
		merged.Description = m.Description
	}
	if set.Body || m.Body != "" {
		merged.Body = m.Body
	}
	if m.Evidence != "" {
		merged.Evidence = m.Evidence
	}
	if m.Claim != "" {
		merged.Claim = m.Claim
	}
	if set.EvidenceNote || m.EvidenceNote != "" {
		merged.EvidenceNote = m.EvidenceNote
	}
	if m.IncidentUUID != "" {
		merged.IncidentUUID = m.IncidentUUID
	}
	if m.CreatedBy != "" {
		merged.CreatedBy = m.CreatedBy
	}
	if err := s.validate(&merged); err != nil {
		return nil, err
	}
	if err := s.db.Save(&merged).Error; err != nil {
		return nil, fmt.Errorf("failed to update memory: %w", err)
	}
	if err := s.SyncMemoryFiles(); err != nil {
		return nil, fmt.Errorf("memory updated but file sync failed: %w", err)
	}
	return &merged, nil
}

// MemoryUpdateSet names the UpdateMemory fields that an empty value clears
// instead of leaving unchanged.
type MemoryUpdateSet struct {
	Body         bool
	EvidenceNote bool
}

// UpsertByName inserts or updates a memory keyed by (scope, name).
// Used by the extractor and Slack feedback flows for idempotent writes —
// e.g. a Slack retry firing a second classify on the same message, or two
// feedback submissions producing the same generated name.
//
// The implementation uses a database-level upsert (ON CONFLICT (scope, name)
// DO UPDATE) so concurrent callers cannot collide on the unique index. The
// previous SELECT-then-INSERT-or-UPDATE pattern was racy: two callers could
// both miss the lookup and then one Create would fail with a unique-constraint
// error, dropping the later update on a path that's contractually idempotent.
//
// On conflict, type/description/body/incident_uuid are overwritten with the
// new request — every caller of UpsertByName supplies a complete record, so
// there's no "merge selectively" semantic. The existing row's ID and
// created_at are preserved. created_by is intentionally excluded from the
// conflict update so operator authorship stays sticky: an agent re-ingest
// cannot silently flip `operator` rows to `agent` (see upsertByNameNoSync
// comments and TestIngestFromDisk_AgentRewriteDoesNotOverwriteOperatorAuthorship).
//
// Both PostgreSQL and SQLite (≥3.24) support the ON CONFLICT clause used here.
func (s *MemoryService) UpsertByName(m *database.Memory) (*database.Memory, error) {
	saved, err := s.upsertByNameNoSync(m)
	if err != nil {
		return nil, err
	}
	if err := s.SyncMemoryFiles(); err != nil {
		return nil, fmt.Errorf("memory upserted but file sync failed: %w", err)
	}
	return saved, nil
}

// ErrMemoryProtected is returned when an agent write targets a memory that an
// operator owns, that summarizes a context file, that changed since it was
// read, or that is gone.
var ErrMemoryProtected = errors.New("memory is protected from agent writes, was changed, or no longer exists")

// UpdateAgentMemory rewrites the agent memory (scope, name) with agent rights,
// only while it is still the row the caller read. Both conditions are in the
// UPDATE, so any write in the meantime wins. evidence_note is compared too:
// the retention cleanup changes it without a new updated_at. The author becomes
// agent, also on a legacy row without one; the source incident stays as stored.
// Unchanged contents keep updated_at, which ranks the manifest.
func (s *MemoryService) UpdateAgentMemory(m, read *database.Memory) (*database.Memory, error) {
	if err := s.validate(m); err != nil {
		return nil, err
	}
	scope, name := strings.TrimSpace(m.Scope), strings.TrimSpace(m.Name)
	updates := map[string]interface{}{
		"type": m.Type, "description": m.Description, "body": m.Body,
		"evidence": m.Evidence, "claim": m.Claim, "evidence_note": m.EvidenceNote,
		"created_by": MemoryCreatedByAgent,
	}
	// The WHERE holds only for the row in read, so comparing with read is
	// comparing with the stored row.
	if m.Type == NormalizeMemoryType(read.Type) && m.Description == read.Description && m.Body == read.Body &&
		m.Evidence == read.Evidence && m.Claim == read.Claim && m.EvidenceNote == read.EvidenceNote {
		updates["updated_at"] = read.UpdatedAt
	}
	res := s.db.Model(&database.Memory{}).Where(memoryWritableWhere, scope, name).
		Where("id = ? AND updated_at = ? AND COALESCE(evidence_note, '') = ?", read.ID, read.UpdatedAt, read.EvidenceNote).
		Updates(updates)
	if res.Error != nil {
		return nil, fmt.Errorf("failed to update memory: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return nil, fmt.Errorf("%w: %s/%s", ErrMemoryProtected, scope, name)
	}
	if err := s.SyncMemoryFiles(); err != nil {
		return nil, fmt.Errorf("memory updated but file sync failed: %w", err)
	}
	var saved database.Memory
	if err := s.db.Where("scope = ? AND name = ?", scope, name).First(&saved).Error; err != nil {
		return nil, fmt.Errorf("failed to read updated memory: %w", err)
	}
	return &saved, nil
}

// DeleteMemory removes a memory by ID and re-syncs files.
func (s *MemoryService) DeleteMemory(id uint) error {
	// The uses follow the memory (ON DELETE CASCADE in PostgreSQL); the
	// explicit delete keeps SQLite, which does not enforce the constraint
	// by default, consistent.
	var result *gorm.DB
	if err := s.db.Transaction(func(tx *gorm.DB) error {
		if tx.Migrator().HasTable(&database.MemoryUse{}) {
			if err := tx.Where("memory_id = ?", id).Delete(&database.MemoryUse{}).Error; err != nil {
				return err
			}
		}
		result = tx.Delete(&database.Memory{}, id)
		return result.Error
	}); err != nil {
		return fmt.Errorf("failed to delete memory: %w", err)
	}
	if result.RowsAffected == 0 {
		return errMemoryNotFound
	}
	if err := s.SyncMemoryFiles(); err != nil {
		return fmt.Errorf("memory deleted but file sync failed: %w", err)
	}
	return nil
}

// GetMemory retrieves a single memory by ID.
func (s *MemoryService) GetMemory(id uint) (*database.Memory, error) {
	found, err := findWithIncidentCounts(s.db.Where("memories.id = ?", id))
	if err != nil || len(found) == 0 {
		return nil, errMemoryNotFound
	}
	return &found[0], nil
}

// ListMemoriesByScope returns all memories in a scope ordered by created_at desc.
// If scope is empty, returns all memories across scopes.
func (s *MemoryService) ListMemoriesByScope(scope string) ([]database.Memory, error) {
	var memories []database.Memory
	q := s.db.Order("created_at desc")
	if scope != "" {
		q = q.Where("scope = ?", scope)
	}
	if err := q.Find(&memories).Error; err != nil {
		return nil, fmt.Errorf("failed to list memories: %w", err)
	}
	return memories, nil
}

// MemoryFilter narrows ListMemories. Empty fields do not filter.
type MemoryFilter struct {
	Scope        string
	Type         string
	IncidentUUID string
	Evidence     string
	// UsedInIncident lists the memories the runs of that incident used
	// (memory_uses), newest use first.
	UsedInIncident string
}

// ListMemories applies optional scope, type and incident filters. Empty
// filters mean "no filter on that field". Used by the REST API filter endpoint.
func (s *MemoryService) ListMemories(f MemoryFilter) ([]database.Memory, error) {
	q := s.db.Order("created_at desc")
	if f.Scope != "" {
		q = q.Where("scope = ?", f.Scope)
	}
	if f.Type != "" {
		q = q.Where("type = ?", f.Type)
	}
	if f.IncidentUUID != "" {
		q = q.Where("incident_uuid = ?", f.IncidentUUID)
	}
	if f.Evidence != "" {
		q = q.Where("evidence = ?", f.Evidence)
	}
	if f.UsedInIncident != "" {
		q = s.db.Joins("JOIN (SELECT memory_id, MAX(at) AS last_at FROM memory_uses WHERE incident_uuid = ? GROUP BY memory_id) u ON u.memory_id = memories.id", f.UsedInIncident).
			Order("u.last_at DESC").Order("memories.id DESC")
		if f.Scope != "" {
			q = q.Where("memories.scope = ?", f.Scope)
		}
		if f.Type != "" {
			q = q.Where("memories.type = ?", f.Type)
		}
		if f.Evidence != "" {
			q = q.Where("memories.evidence = ?", f.Evidence)
		}
	}
	memories, err := findWithIncidentCounts(q)
	if err != nil {
		return nil, fmt.Errorf("failed to list memories: %w", err)
	}
	return memories, nil
}

// ListAllScopes returns the set of distinct scopes present in the table.
func (s *MemoryService) ListAllScopes() ([]string, error) {
	var scopes []string
	if err := s.db.Model(&database.Memory{}).Distinct("scope").Order("scope asc").Pluck("scope", &scopes).Error; err != nil {
		return nil, fmt.Errorf("failed to list scopes: %w", err)
	}
	return scopes, nil
}

// CountByIncidentUUID returns how many memories already record this incident
// as origin. When createdBy is non-empty, the count is restricted to memories
// authored by that role (e.g. "agent" or "operator").
//
// The extractor passes MemoryCreatedByAgent so that operator feedback written
// against the same incident — either via the UI feedback endpoint or the
// Slack feedback classifier — does NOT mark extraction as "already done"
// and short-circuit the post-completion run.
func (s *MemoryService) CountByIncidentUUID(incidentUUID string, createdBy string) (int64, error) {
	var n int64
	q := s.db.Model(&database.Memory{}).Where("incident_uuid = ?", incidentUUID)
	if createdBy != "" {
		q = q.Where("created_by = ?", createdBy)
	}
	if err := q.Count(&n).Error; err != nil {
		return 0, fmt.Errorf("failed to count memories by incident: %w", err)
	}
	return n, nil
}

// TruncateMemoryBody trims s to at most MemoryBodyMaxBytes bytes without
// splitting a UTF-8 character mid-byte. No ellipsis is added — body content
// is large and the size cap is approximate by design.
//
// PostgreSQL text columns require valid UTF-8, so naive byte slicing on
// multibyte input would cause INSERT to fail with "invalid byte sequence".
// Used by both feedback ingest paths (HTTP and Slack).
func TruncateMemoryBody(s string) string {
	if len(s) <= MemoryBodyMaxBytes {
		return s
	}
	cut := MemoryBodyMaxBytes
	for cut > 0 && (s[cut]&0xC0) == 0x80 {
		cut--
	}
	return s[:cut]
}

// MemoryGenerationEnabled reports the operator's agent-memory gate
// (GeneralSettings.MemoryGenerationEnabled). It fails open: when the setting
// cannot be read, agents keep writing memory as they did before the gate.
func MemoryGenerationEnabled() bool {
	gs, err := database.GetOrCreateGeneralSettings()
	if err != nil {
		slog.Debug("memory generation gate: read general settings", "err", err)
		return true
	}
	return gs.GetMemoryGenerationEnabled()
}

// errMemoryNotFound is the canonical "not found" error returned to handlers.
// Use errors.Is(err, errMemoryNotFound) to detect.
var errMemoryNotFound = errors.New("memory not found")

// IsMemoryNotFoundErr reports whether err signals a missing memory.
func IsMemoryNotFoundErr(err error) bool {
	return errors.Is(err, errMemoryNotFound)
}

// validate enforces field caps and type membership. It also normalizes a
// legacy type to fact in place, so every write path stores fact/feedback.
func (s *MemoryService) validate(m *database.Memory) error {
	m.Type = NormalizeMemoryType(m.Type)
	scope := strings.TrimSpace(m.Scope)
	if scope == "" {
		return fmt.Errorf("scope cannot be empty")
	}
	// validMemoryName enforces both the slug pattern AND the
	// MemoryNameMaxLen cap, which keeps the scope under the filesystem
	// NAME_MAX limit. Same helper for both fields by design.
	if !validMemoryName(scope) {
		return fmt.Errorf("scope must be slug-safe (lowercase a-z, 0-9, hyphen) and ≤%d chars", MemoryNameMaxLen)
	}
	if !ValidMemoryType(m.Type) {
		return fmt.Errorf("invalid memory type %q (allowed: %s)", m.Type, strings.Join(AllMemoryTypes(), ", "))
	}
	name := strings.TrimSpace(m.Name)
	if name == "" {
		return fmt.Errorf("name cannot be empty")
	}
	if !validMemoryName(name) {
		return fmt.Errorf("name must be slug-safe (lowercase a-z, 0-9, hyphen) and ≤%d chars", MemoryNameMaxLen)
	}
	if len(m.Description) > MemoryDescriptionMaxLen {
		return fmt.Errorf("description exceeds %d chars", MemoryDescriptionMaxLen)
	}
	if strings.TrimSpace(m.Description) == "" {
		return fmt.Errorf("description cannot be empty")
	}
	if len(m.Body) > MemoryBodyMaxBytes {
		return fmt.Errorf("body exceeds %d bytes", MemoryBodyMaxBytes)
	}
	if m.CreatedBy != "" && m.CreatedBy != MemoryCreatedByAgent && m.CreatedBy != MemoryCreatedByOperator {
		return fmt.Errorf("created_by must be %q, %q, or empty", MemoryCreatedByAgent, MemoryCreatedByOperator)
	}
	return validateMemoryEvidence(m)
}

var memoryNameRegex = regexp.MustCompile(`^[a-z0-9]+(?:-[a-z0-9]+)*$`)

// validMemoryName enforces a slug-safe name. We use the same convention for
// scope dirs and filenames so the on-disk layout has no surprises.
func validMemoryName(name string) bool {
	if name == "" || len(name) > MemoryNameMaxLen {
		return false
	}
	return memoryNameRegex.MatchString(name)
}

// SlugifyMemoryName converts a free-form description/title into a slug-safe
// memory name. Returns "memory" if the input is empty after slugification.
// Exposed so the Slack feedback flow and extractor can derive names from
// LLM-generated summaries.
func SlugifyMemoryName(s string) string {
	out := slugify(s)
	// slugify already lowercases, hyphenates, and trims to 100 chars; "runbook"
	// fallback is its choice. We override to "memory" so log lines disambiguate.
	if out == "" || out == "runbook" {
		return "memory"
	}
	return out
}

// Manifest caps. Manifests are injected into prompts and stay small; a hard
// byte cap also protects the prompt from runaway growth as memory accumulates.
const (
	manifestMaxLines = 200
	manifestMaxBytes = 25 * 1024
	manifestFile     = "MEMORY.md"

	// manifestMaxEntriesPerScope caps the total entries written to a scope's
	// MEMORY.md manifest. The most-recently-updated ones fill up to this many
	// slots; older entries are excluded from the manifest but their files remain
	// on disk.
	manifestMaxEntriesPerScope = 150

	// manifestMaxFeedbackEntries reserves part of the manifest for feedback,
	// so a burst of new facts cannot push operator instructions out of the
	// prompt, and a pile of feedback cannot push out every fact.
	manifestMaxFeedbackEntries = 50

	// maxMemoryFileBytes caps the per-file size IngestFromDisk will read.
	// The agent worker has rw access to the shared memory mount, so a
	// prompt-injected or buggy memory-writer could plant a huge .md and
	// OOM the API. 1 MiB is well above any reasonable agent-produced
	// memory and small enough that a hostile file is rejected cheaply.
	maxMemoryFileBytes int64 = 1 << 20
)

// SyncMemoryFiles writes one directory per scope under memoryDir:
//
//	<memoryDir>/<scope>/MEMORY.md           — manifest (≤ manifestMax* caps)
//	<memoryDir>/<scope>/<name>.md           — one file per memory, with
//	                                          YAML frontmatter and body.
//
// The file name is the memory name, the same name the memory-writer agent
// writes, so the agent updates a memory by rewriting the file the API wrote.
// (scope, name) is unique, so names cannot collide inside a scope dir.
//
// Stale scope directories and files are removed.
//
// The agent worker has rw access to /akmatori/memory, so a prompt-injected
// memory-writer could plant a symlink at <memoryDir>/<scope> or
// <memoryDir>/<scope>/<file> pointing at API-owned files outside the memory
// tree (e.g. /akmatori/secrets/postgres_password). Plain os.WriteFile would
// follow such a symlink and truncate the target as UID 1000. To prevent that,
// every path lookup goes through *os.Root (openat-style, rejects symlinks
// that escape the root) and every file write uses O_NOFOLLOW (rejects a
// symlink at the final component). Scope dirs are Lstat'd before any write
// so a swapped-in symlink/non-directory is detected and skipped rather than
// followed.
func (s *MemoryService) SyncMemoryFiles() error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	// /akmatori/memory is shared between the API (UID 1000) and the agent
	// worker (UID 1001, different group) — the memory-writer subagent writes
	// directly into the scope directories the API creates here. Default 0755
	// dirs / 0644 files would block the agent's "other" writes, so widen to
	// 0777 / 0666 explicitly. init-dirs runs `chmod -R g+rwX,o+rwX
	// /akmatori/memory` once at compose-up; this MkdirAll + chmod keeps the
	// widening idempotent for scope directories the API creates later.
	if err := os.MkdirAll(s.memoryDir, 0777); err != nil {
		return fmt.Errorf("failed to create memory directory: %w", err)
	}
	if err := os.Chmod(s.memoryDir, 0777); err != nil {
		slog.Warn("failed to widen memory directory permissions", "dir", s.memoryDir, "err", err)
	}

	root, err := os.OpenRoot(s.memoryDir)
	if err != nil {
		return fmt.Errorf("open memory root: %w", err)
	}
	defer func() { _ = root.Close() }()

	var memories []database.Memory
	if err := s.db.Order("created_at desc").Find(&memories).Error; err != nil {
		return fmt.Errorf("failed to query memories: %w", err)
	}

	byScope := make(map[string][]database.Memory)
	for _, m := range memories {
		byScope[m.Scope] = append(byScope[m.Scope], m)
	}

	expectedScopes := make(map[string]bool, len(byScope))
	for scope, entries := range byScope {
		expectedScopes[scope] = true

		// Lstat before any mkdir/write: if the agent planted a symlink or a
		// non-directory at this scope path, refuse to follow it. We do NOT
		// remove it — that's the agent's mount and an operator may want to
		// inspect what got planted before it disappears.
		if info, lerr := root.Lstat(scope); lerr == nil {
			if info.Mode()&os.ModeSymlink != 0 {
				slog.Warn("memory sync: scope path is a symlink; skipping", "scope", scope)
				continue
			}
			if !info.IsDir() {
				slog.Warn("memory sync: scope path is not a directory; skipping", "scope", scope, "mode", info.Mode().String())
				continue
			}
		}

		if err := root.MkdirAll(scope, 0777); err != nil {
			return fmt.Errorf("failed to create scope dir %s: %w", scope, err)
		}
		// MkdirAll honors the process umask, so re-chmod to the intended mode.
		if err := root.Chmod(scope, 0777); err != nil {
			slog.Warn("failed to widen scope dir permissions", "scope", scope, "err", err)
		}

		scopeRoot, err := root.OpenRoot(scope)
		if err != nil {
			slog.Warn("memory sync: open scope subroot", "scope", scope, "err", err)
			continue
		}

		expectedFiles := map[string]bool{manifestFile: true}
		var writeErr error
		for _, m := range entries {
			fileName := m.Name + ".md"
			expectedFiles[fileName] = true
			body := renderMemoryFile(m)
			if err := writeMemoryFileInRoot(scopeRoot, fileName, []byte(body)); err != nil {
				writeErr = fmt.Errorf("failed to write memory file %s/%s: %w", scope, fileName, err)
				break
			}
		}
		if writeErr != nil {
			_ = scopeRoot.Close()
			return writeErr
		}

		manifestEntries, truncatedCount := limitManifestEntries(entries, manifestMaxEntriesPerScope)
		manifest := renderManifest(scope, manifestEntries)
		if truncatedCount > 0 {
			manifest += fmt.Sprintf("<!-- truncated: %d more entries not shown -->\n", truncatedCount)
		}
		if err := writeMemoryFileInRoot(scopeRoot, manifestFile, []byte(manifest)); err != nil {
			_ = scopeRoot.Close()
			return fmt.Errorf("failed to write manifest %s/%s: %w", scope, manifestFile, err)
		}

		if err := removeStaleFilesInRoot(scopeRoot, expectedFiles); err != nil {
			slog.Warn("failed to clean stale memory files", "scope", scope, "err", err)
		}
		if err := scopeRoot.Close(); err != nil {
			slog.Warn("failed to close memory scope root", "scope", scope, "err", err)
		}
	}

	if err := removeStaleScopesInRoot(root, expectedScopes); err != nil {
		slog.Warn("failed to clean stale memory scope dirs", "err", err)
	}

	return nil
}

// writeTmpCounter disambiguates concurrent writes to the same scope from
// within a single process. Combined with pid + nanosecond clock + the
// original basename, it produces tmp names that cannot collide in practice.
var writeTmpCounter uint64

// writeMemoryFileInRoot writes data to <root>/<name> using a temp-file-and-
// rename pattern: open a fresh tmp file with O_CREATE|O_EXCL|O_NOFOLLOW,
// write the data, then atomically rename it onto <name>.
//
// Why this shape: the agent worker has rw access to the memory mount and a
// prompt-injected memory-writer could plant a symlink, FIFO, or socket at
// the canonical slot. Opening <name> directly for write is TOCTOU-unsafe —
// even with a pre-Lstat, a writer could swap a FIFO with a pre-attached
// reader into the slot between the check and the open, and our memory
// content would flow to the attacker's reader instead of landing on disk.
// rename(2) on Linux replaces the destination entry atomically without
// opening it for write, so an attacker-planted FIFO/symlink/regular file
// at <name> is replaced by our fresh regular file and the original target
// (for a symlink) is never touched.
//
// O_EXCL on the tmp open guarantees we create a fresh regular file at a
// previously-unused name. O_NOFOLLOW rejects a symlink at the tmp slot
// too. Any tmp files left behind by a crash between open and rename are
// cleaned up by removeStaleFilesInRoot on the next successful sync (their
// names aren't in expectedFiles).
func writeMemoryFileInRoot(root *os.Root, name string, data []byte) error {
	tmpName := fmt.Sprintf("%s.tmp.%d.%d.%d", name, os.Getpid(), time.Now().UnixNano(), atomic.AddUint64(&writeTmpCounter, 1))

	openFlags := os.O_WRONLY | os.O_CREATE | os.O_EXCL | syscall.O_NOFOLLOW
	f, err := root.OpenFile(tmpName, openFlags, 0666)
	if err != nil {
		return fmt.Errorf("open tmp %s: %w", tmpName, err)
	}
	// The agent worker (UID 1001) rewrites these files in place through its
	// write tool, so they must stay writable by "other". OpenFile honors the
	// umask (0666 becomes 0644 under umask 022); fchmod does not.
	if err := f.Chmod(0666); err != nil {
		_ = f.Close()
		_ = root.Remove(tmpName)
		return fmt.Errorf("chmod tmp %s: %w", tmpName, err)
	}
	_, writeErr := f.Write(data)
	closeErr := f.Close()
	if writeErr != nil {
		_ = root.Remove(tmpName)
		return writeErr
	}
	if closeErr != nil {
		_ = root.Remove(tmpName)
		return closeErr
	}
	if err := root.Rename(tmpName, name); err != nil {
		_ = root.Remove(tmpName)
		return fmt.Errorf("rename %s -> %s: %w", tmpName, name, err)
	}
	return nil
}

// IngestFromDisk walks <memoryDir>/<scope>/*.md (skipping MEMORY.md) and
// upserts each well-formed memory file into the database keyed by (scope, name).
// Paths that escape a known scope directory are rejected. Files that fail to
// parse or validate are logged and skipped (a copy stays in
// memory-import-backup). A database failure returns an error without the
// final sync, so the caller can retry without losing files.
//
// Idempotency: re-running on the same directory state is a no-op at the row
// level (UpsertByName conflict on (scope, name) overwrites in place). The
// caller (UpdateIncidentComplete) tolerates being called more than once for
// the same incident.
//
// CreatedBy is forced to "agent" for every parsed file regardless of what the
// frontmatter claims. The memory directory is rw-mounted into the agent worker
// so a prompt-injected memory-writer could write `created_by: operator` to
// escalate authorship; the file-level field is untrusted. Operator authorship
// is still preserved at the DB level because upsertByNameNoSync's DoUpdates
// excludes created_by, so an operator-authored row that already exists in DB
// (created via the API's authenticated CreateMemory / UpsertByName paths) is
// never flipped to agent on re-ingest of its SyncMemoryFiles-written file.
//
// All files are read and parsed first, then upserted in a single batch. The
// per-row UpsertByName path otherwise triggers SyncMemoryFiles, which rewrites
// every file from the database and purges "stale" files
// from the scope dir — including any file the read pass hasn't gotten to yet.
// Collecting all parsed memories first decouples reading from rewriting and
// keeps the cost linear instead of O(N²) full re-syncs.
func (s *MemoryService) IngestFromDisk(ctx context.Context) error {
	if s.memoryDir == "" {
		return fmt.Errorf("memory directory not configured")
	}
	// No MemoryGenerationEnabled check: this is the one-time import of the
	// old disk mirror. The old per-run ingest already discarded agent files
	// while generation was off, so files left now are hand edits (or crash
	// leftovers), and the sync after this import would delete them.

	rootAbs, err := filepath.Abs(s.memoryDir)
	if err != nil {
		return fmt.Errorf("resolve memory dir: %w", err)
	}
	// Copy the directory once before anything can change it: the sync after
	// the import rewrites every file from the database and removes files
	// that have no row, including files that failed to import.
	if err := backupMemoryDirOnce(rootAbs); err != nil {
		return fmt.Errorf("back up memory dir before import: %w", err)
	}

	// os.OpenRoot pins the directory tree to a single inode and rejects any
	// path component that escapes the root via symlink or `..`. The previous
	// implementation used path-string operations (os.ReadDir on rootAbs and
	// then on filepath.Join(rootAbs, scope)), which only protected against
	// symlinks at the *final* component via O_NOFOLLOW. A prompt-injected
	// memory-writer could plant a symlink at <memoryDir>/<scope> pointing
	// outside the tree and the path-string walk would silently follow it
	// during ReadDir. Going through *os.Root for all subsequent reads /
	// opens makes the whole walk rooted at the original inode.
	root, err := os.OpenRoot(rootAbs)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return fmt.Errorf("open memory root: %w", err)
	}
	defer func() { _ = root.Close() }()

	scopeEntries, err := readDirFromRoot(root, ".")
	if err != nil {
		return fmt.Errorf("read memory dir: %w", err)
	}

	// Two-pass walk: collect first, upsert second. See doc comment above.
	type parsedEntry struct {
		mem       *database.Memory
		legacy    bool // true if filename matches the legacy `<id>-<name>.md`
		tombstone bool // true if frontmatter carried `deleted: true`
		gradeless bool // true if the file carried no evidence grade
	}
	var parsed []*parsedEntry
	for _, scopeEnt := range scopeEntries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !scopeEnt.IsDir() {
			continue
		}
		scope := scopeEnt.Name()
		if !validMemoryName(scope) {
			slog.Debug("memory ingest: skipping non-slug scope dir", "scope", scope)
			continue
		}

		files, err := readDirFromRoot(root, scope)
		if err != nil {
			slog.Warn("memory ingest: read scope dir", "scope", scope, "err", err)
			continue
		}
		// Deduplicate by (scope, name): a directory synced by an older
		// release can hold both `<name>.md` (the agent's write) and the
		// legacy `<id>-<name>.md` snapshot. Prefer the `<name>.md` entry —
		// the legacy file is a stale copy that the post-batch sync purges.
		// Falling back to lex-sort order is unreliable: a short numeric id
		// can sort before the name (e.g. id 5, name "3foo" produces
		// "5-3foo.md" > "3foo.md") and the legacy form would wrongly win.
		seenInScope := map[string]int{}
		for _, f := range files {
			if f.IsDir() || f.Name() == manifestFile {
				continue
			}
			if !strings.HasSuffix(f.Name(), ".md") {
				continue
			}
			// readDirFromRoot returns leaf names only (no slashes, no ".."),
			// so building the rel path can't escape `scope`. The agent worker
			// has rw access to this mount (docker-compose.yml :184), so a
			// prompt-injected memory-writer could plant a symlink, FIFO,
			// socket, or oversized file. We defend in depth: DirEntry.Type()
			// is a cheap fast-path that rejects obvious non-regular entries
			// seen at readdir time, then the root.OpenFile + fstat below is
			// what makes the check TOCTOU-free (the descriptor pins a
			// specific inode and *os.Root refuses to traverse outside the
			// pinned root, so a writer swapping any path component
			// afterwards can't redirect our read).
			if !f.Type().IsRegular() {
				slog.Warn("memory ingest: skipping non-regular file", "scope", scope, "name", f.Name(), "mode", f.Type().String())
				continue
			}
			rel := filepath.Join(scope, f.Name())

			data, ok := readMemoryFileFromRoot(root, rel)
			if !ok {
				continue
			}
			mem, tombstone, err := parseMemoryFile(data, scope)
			if err != nil {
				slog.Warn("memory ingest: parse file", "path", rel, "err", err)
				continue
			}
			gradeless := false
			if !tombstone {
				// Force agent authorship: the file's frontmatter is agent-
				// controlled and cannot be trusted to claim operator
				// authorship. Operator authorship is preserved at the DB
				// level via upsertByNameNoSync's DoUpdates exclusion of
				// created_by — see this function's doc comment.
				mem.CreatedBy = MemoryCreatedByAgent
				// A file with no grade predates grades: nobody assessed it.
				// A new row is unverified with the legacy note; an existing
				// row keeps its grade (the upgrade backfill already graded
				// it, and the import must not undo that). Then the agent
				// rules apply (no confirmed, causes unverified).
				gradeless = mem.Evidence == ""
				if gradeless {
					mem.Evidence = MemoryEvidenceUnverified
					if mem.EvidenceNote == "" {
						mem.EvidenceNote = MemoryLegacyEvidenceNote
					}
				}
				if _, err := ApplyAgentMemoryEvidence(mem); err != nil {
					slog.Info("memory ingest: invalid evidence, storing as unverified", "scope", scope, "name", mem.Name, "err", err)
					mem.Evidence, mem.Claim = MemoryEvidenceUnverified, ""
					if _, err := ApplyAgentMemoryEvidence(mem); err != nil {
						slog.Warn("memory ingest: evidence", "scope", scope, "name", mem.Name, "err", err)
						continue
					}
				}
				// The writer is told ≤500 chars but miscounts; validate()
				// would then refuse the whole file and the update is lost.
				// Cut the summary instead: parseMemoryFile has already
				// removed the repeated description from the body against
				// the full text, so a long one stays readable in the body.
				if len(mem.Description) > MemoryDescriptionMaxLen {
					slog.Info("memory ingest: description cut to the limit", "scope", scope, "name", mem.Name, "bytes", len(mem.Description))
					mem.Description = draftDescription(mem.Description)
				}
			}

			entry := &parsedEntry{mem: mem, legacy: legacyIngestName(f.Name(), mem.Name), tombstone: tombstone, gradeless: gradeless}
			if idx, ok := seenInScope[mem.Name]; ok {
				prior := parsed[idx]
				switch {
				case entry.tombstone:
					// Agent's deletion intent always wins, regardless of
					// which file (legacy or plain) the tombstone landed on.
					parsed[idx] = entry
				case prior.tombstone:
					// Existing tombstone wins; a sibling non-tombstone file
					// is a stale snapshot that the post-batch sync will purge.
				case prior.legacy && !entry.legacy:
					// Prefer `<name>.md` over a legacy `<id>-<name>.md`
					// snapshot.
					parsed[idx] = entry
				case prior.legacy == entry.legacy:
					// Same form, later wins (stable for re-ingest determinism).
					parsed[idx] = entry
				}
				continue
			}
			seenInScope[mem.Name] = len(parsed)
			parsed = append(parsed, entry)
		}
	}

	ingested := 0
	deleted := 0
	tombstoneFailure := false
	upsertFailures := 0
	for _, entry := range parsed {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.tombstone {
			n, err := s.deleteByScopeAndNameNoSync(entry.mem.Scope, entry.mem.Name)
			if err != nil {
				slog.Warn("memory ingest: tombstone delete", "scope", entry.mem.Scope, "name", entry.mem.Name, "err", err)
				tombstoneFailure = true
				continue
			}
			if n > 0 {
				deleted++
			}
			// Always count as a change so the post-batch sync runs and the
			// tombstone file itself is purged from disk even when the DB row
			// had already been removed by an earlier ingest.
			continue
		}
		if err := s.validate(entry.mem); err != nil {
			// Permanent: retrying will not help. The file stays in the backup.
			slog.Warn("memory ingest: invalid file skipped (a copy is in "+memoryImportBackupDir+")", "scope", entry.mem.Scope, "name", entry.mem.Name, "err", err)
			continue
		}
		if _, err := s.upsertByNameNoSyncOpts(entry.mem, entry.gradeless); err != nil {
			slog.Warn("memory ingest: upsert", "scope", entry.mem.Scope, "name", entry.mem.Name, "err", err)
			upsertFailures++
			continue
		}
		ingested++
	}
	if upsertFailures > 0 || tombstoneFailure {
		// A database failure may be temporary. Do not sync (it would
		// delete the files that did not import) and let the caller retry.
		return fmt.Errorf("memory ingest: %d upserts failed, tombstone failure=%v; files kept for a retry", upsertFailures, tombstoneFailure)
	}

	// Single sync after the batch instead of one per row: SyncMemoryFiles
	// reads the full memories table and rewrites every file, so calling it
	// inside the loop turned ingest into O(N²) disk churn. A sync after
	// deletions cleans up the `<name>.md` tombstone the agent wrote (and
	// any legacy `<id>-<name>.md` snapshot), since neither matches an
	// existing row in expectedFiles. len(parsed) > 0
	// subsumes the ingested/deleted cases (an upsert error or a tombstone
	// for an unknown slug both leave the file in parsed without bumping
	// the counters) and ensures the orphaned file gets purged regardless.
	// Skip the sync if any tombstone DB delete failed: SyncMemoryFiles
	// would rewrite the memory file over the tombstone, making the failed
	// deletion unretryable on the next ingest.
	if len(parsed) > 0 && !tombstoneFailure {
		if err := s.SyncMemoryFiles(); err != nil {
			slog.Warn("memory ingest: post-batch sync failed", "err", err)
		}
	}

	slog.Info("memory ingest complete", "ingested", ingested, "deleted", deleted)
	return nil
}

// deleteByScopeAndNameNoSync removes the memory row keyed by (scope, name)
// without triggering SyncMemoryFiles. Returns the number of rows deleted (0
// when no matching row exists — a tombstone for an unknown slug is a no-op,
// not an error, so the post-batch sync still purges the orphaned file).
func (s *MemoryService) deleteByScopeAndNameNoSync(scope, name string) (int64, error) {
	scope = strings.TrimSpace(scope)
	name = strings.TrimSpace(name)
	if scope == "" || name == "" {
		return 0, fmt.Errorf("scope and name required for tombstone delete")
	}
	result := s.db.Where("scope = ? AND name = ?", scope, name).Delete(&database.Memory{})
	if result.Error != nil {
		return 0, fmt.Errorf("delete memory by scope/name: %w", result.Error)
	}
	return result.RowsAffected, nil
}

// readDirFromRoot is a thin wrapper around root.Open + Readdir that mirrors
// os.ReadDir's semantics (sorted by name, returning DirEntry) but keeps every
// path lookup pinned to *os.Root. The standard library's os.ReadDir resolves
// its path argument via the global filesystem namespace, which would re-walk
// /akmatori/memory/<scope> through any symlink an attacker swapped in after
// the previous readdir saw a real directory there. Using root.Open with
// path components like "." or "<scope>" makes the resolution happen via
// openat(rootFd, name) so a swapped-in symlink at any intermediate level
// can only resolve to something still under the original root inode.
func readDirFromRoot(root *os.Root, name string) ([]os.DirEntry, error) {
	dir, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer func() { _ = dir.Close() }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	return entries, nil
}

// readMemoryFileFromRoot opens `rel` relative to the pinned root with
// O_NOFOLLOW|O_NONBLOCK so:
//   - a symlink swapped in at any intermediate path component can only
//     resolve to a location still under the original root (os.Root refuses
//     to traverse outside its pinned directory),
//   - O_NOFOLLOW rejects a symlink at the final component,
//   - O_NONBLOCK keeps us from hanging if a FIFO ever slips past the
//     readdir-time DirEntry.Type() filter (O_NOFOLLOW alone wouldn't catch
//     a pre-existing pipe or socket),
//   - fstat on the descriptor (rather than a pre-read Lstat on the path) is
//     the only TOCTOU-free regular-file check — a writer can't invalidate
//     it after the fact because we hold the fd,
//   - the size check + io.LimitReader cap the read at maxMemoryFileBytes
//     so a file growing under us can't OOM the API.
//
// Returns (data, true) on success, (nil, false) on any skip reason
// already logged.
func readMemoryFileFromRoot(root *os.Root, rel string) ([]byte, bool) {
	f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		slog.Warn("memory ingest: open file", "path", rel, "err", err)
		return nil, false
	}
	defer func() { _ = f.Close() }()

	info, err := f.Stat()
	if err != nil {
		slog.Warn("memory ingest: fstat file", "path", rel, "err", err)
		return nil, false
	}
	if !info.Mode().IsRegular() {
		slog.Warn("memory ingest: skipping non-regular file (fstat)", "path", rel, "mode", info.Mode().String())
		return nil, false
	}
	if info.Size() > maxMemoryFileBytes {
		slog.Warn("memory ingest: skipping oversized file", "path", rel, "size", info.Size(), "limit", maxMemoryFileBytes)
		return nil, false
	}

	data, err := io.ReadAll(io.LimitReader(f, maxMemoryFileBytes))
	if err != nil {
		slog.Warn("memory ingest: read file", "path", rel, "err", err)
		return nil, false
	}
	return data, true
}

// legacyIngestName reports whether the on-disk filename matches the
// `<id>-<name>.md` shape that SyncMemoryFiles wrote before files were named
// `<name>.md`. When both forms exist for the same memory, ingest prefers
// `<name>.md`; the next sync removes the legacy file.
func legacyIngestName(filename, name string) bool {
	plain := name + ".md"
	if filename == plain {
		return false
	}
	suffix := "-" + plain
	if !strings.HasSuffix(filename, suffix) {
		return false
	}
	prefix := filename[:len(filename)-len(suffix)]
	if prefix == "" {
		return false
	}
	for _, r := range prefix {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// upsertByNameNoSync is the shared upsert primitive used by both UpsertByName
// (which then triggers a single-row SyncMemoryFiles) and IngestFromDisk
// (which batches one sync at the end of the walk to avoid O(N²) disk churn,
// since each per-row sync re-reads the whole table and rewrites every file).
//
// created_by is intentionally NOT in DoUpdates: on conflict the existing
// authorship is preserved so an agent re-ingest of an operator-authored slug
// cannot silently flip the row from `operator` to `agent`. New rows still get
// their created_by set via the INSERT path. Operator edits flow through
// MemoryService.Update (a plain UPDATE), so this restriction only affects
// the ingest/upsert collision case.
//
// The conflict update only fires when the content differs. IngestFromDisk
// re-reads every file on disk, including the unchanged `<name>.md`
// snapshots that SyncMemoryFiles wrote, so an unconditional update stamped
// the whole table with one ingest time after every incident. The manifest
// keeps the newest-by-UpdatedAt entries, so that made its selection
// arbitrary.
func (s *MemoryService) upsertByNameNoSync(m *database.Memory) (*database.Memory, error) {
	return s.upsertByNameNoSyncOpts(m, false)
}

// upsertByNameNoSyncOpts is upsertByNameNoSync with keepEvidence: when true,
// a conflict leaves the stored evidence, claim and evidence_note alone (the
// values in m are used only for a new row). IngestFromDisk sets it for a file
// without a grade: the file says nothing about evidence, and the upgrade
// import must not turn the backfilled grades into unverified or stamp
// updated_at on every row.
func (s *MemoryService) upsertByNameNoSyncOpts(m *database.Memory, keepEvidence bool) (*database.Memory, error) {
	if err := s.validate(m); err != nil {
		return nil, err
	}
	m.Scope = strings.TrimSpace(m.Scope)
	m.Name = strings.TrimSpace(m.Name)

	// An operator upsert (proposal approval, Slack feedback, from-text) also
	// takes ownership: the row becomes created_by=operator, which the gateway
	// memory tools never change. Other upserts keep the stored authorship.
	columns := []string{"type", "description", "body", "incident_uuid", "updated_at"}
	changed := "memories.type <> excluded.type" +
		" OR memories.description <> excluded.description" +
		" OR memories.body <> excluded.body" +
		" OR COALESCE(memories.incident_uuid, '') <> COALESCE(excluded.incident_uuid, '')"
	if !keepEvidence {
		columns = append(columns, "evidence", "claim", "evidence_note")
		changed += " OR COALESCE(memories.evidence, '') <> COALESCE(excluded.evidence, '')" +
			" OR COALESCE(memories.claim, '') <> COALESCE(excluded.claim, '')" +
			" OR COALESCE(memories.evidence_note, '') <> COALESCE(excluded.evidence_note, '')"
	}
	if m.CreatedBy == MemoryCreatedByOperator {
		columns = append(columns, "created_by")
		changed += " OR COALESCE(memories.created_by, '') <> excluded.created_by"
	}
	if err := s.db.Clauses(clause.OnConflict{
		Columns:   []clause.Column{{Name: "scope"}, {Name: "name"}},
		DoUpdates: clause.AssignmentColumns(columns),
		Where:     clause.Where{Exprs: []clause.Expression{clause.Expr{SQL: changed}}},
	}).Create(m).Error; err != nil {
		return nil, fmt.Errorf("failed to upsert memory: %w", err)
	}

	var saved database.Memory
	if err := s.db.Where("scope = ? AND name = ?", m.Scope, m.Name).First(&saved).Error; err != nil {
		return nil, fmt.Errorf("failed to read upserted memory: %w", err)
	}
	return &saved, nil
}

// parseMemoryFile decodes a memory markdown file (YAML frontmatter + body)
// into a Memory ready for UpsertByName. The scope argument is the on-disk
// directory the file came from; if the file's frontmatter scope is empty or
// mismatches, the on-disk scope wins (the directory layout is authoritative).
//
// When the frontmatter contains `deleted: true`, the file is parsed as a
// tombstone: only scope and name are populated on the returned Memory and the
// second return value is true. Description/type/body are not required and any
// values present are ignored — the caller deletes the corresponding DB row.
func parseMemoryFile(data []byte, scope string) (*database.Memory, bool, error) {
	src := strings.TrimLeft(string(data), " \t\r\n")
	const fence = "---"
	if !strings.HasPrefix(src, fence) {
		return nil, false, fmt.Errorf("missing opening frontmatter fence")
	}
	rest := strings.TrimLeft(src[len(fence):], "\r\n")
	end := strings.Index(rest, "\n"+fence)
	if end < 0 {
		return nil, false, fmt.Errorf("missing closing frontmatter fence")
	}
	fmBytes := rest[:end]
	body := strings.TrimLeft(rest[end+len("\n"+fence):], "\r\n")

	var fm memoryFrontmatter
	if err := yaml.Unmarshal([]byte(fmBytes), &fm); err != nil {
		return nil, false, fmt.Errorf("parse frontmatter: %w", err)
	}
	if strings.TrimSpace(fm.Name) == "" {
		return nil, false, fmt.Errorf("frontmatter missing name")
	}

	if fm.Deleted {
		// Defense in depth: the deletion path bypasses upsert's validate(), so
		// reject tombstones whose name is not a slug-safe identifier. The SQL
		// is parameterized so injection is not possible, but a name like
		// "../foo" or one containing whitespace points the agent at a row that
		// the canonical path could never have written. Refusing parse here
		// makes the tombstone a no-op rather than a silent miss.
		tombstoneName := strings.TrimSpace(fm.Name)
		if !validMemoryName(tombstoneName) {
			return nil, false, fmt.Errorf("invalid tombstone name %q", tombstoneName)
		}
		return &database.Memory{
			Scope: scope,
			Name:  tombstoneName,
		}, true, nil
	}

	if strings.TrimSpace(fm.Description) == "" {
		return nil, false, fmt.Errorf("frontmatter missing description")
	}
	// A legacy type maps to fact; anything else unknown becomes fact too,
	// so a typo in an agent-written file does not drop the memory.
	memType := NormalizeMemoryType(fm.Type)
	if !ValidMemoryType(memType) {
		slog.Info("memory ingest: unknown type, storing as fact", "scope", scope, "name", fm.Name, "type", fm.Type)
		memType = MemoryTypeFact
	}

	// Strip the `# <name>` header and the description echo so the persisted
	// Body field doesn't duplicate frontmatter content on every round-trip.
	body = stripBodyHeader(body, fm.Name, fm.Description)

	return &database.Memory{
		Scope:        scope,
		Type:         memType,
		Name:         strings.TrimSpace(fm.Name),
		Description:  strings.ReplaceAll(strings.TrimSpace(fm.Description), "\n", " "),
		Body:         body,
		IncidentUUID: strings.TrimSpace(fm.IncidentUUID),
		CreatedBy:    strings.TrimSpace(fm.CreatedBy),
		Evidence:     strings.TrimSpace(fm.Evidence),
		Claim:        strings.TrimSpace(fm.Claim),
		EvidenceNote: strings.TrimSpace(fm.EvidenceNote),
	}, false, nil
}

// stripBodyHeader removes the `# <name>` heading and the description echo
// that renderMemoryFile emits at the top of the body, leaving only the
// caller-supplied long-form body. The renderer is the inverse of this
// helper — together they form a clean round-trip.
func stripBodyHeader(body, name, description string) string {
	body = strings.TrimLeft(body, " \t\n\r")

	header := "# " + name
	if strings.HasPrefix(body, header+"\n") {
		body = body[len(header)+1:]
	} else if strings.HasPrefix(body, header+"\r\n") {
		body = body[len(header)+2:]
	}
	body = strings.TrimLeft(body, " \t\n\r")

	desc := strings.ReplaceAll(strings.TrimSpace(description), "\n", " ")
	if desc != "" && strings.HasPrefix(body, desc) {
		rest := body[len(desc):]
		// Only treat the prefix as the rendered description echo when it
		// ends at a line boundary. renderMemoryFile always emits the
		// description on its own line (`%s\n\n`), so if the body begins
		// with the description as a topic sentence that continues onto
		// the same line, we must leave it alone — stripping it would
		// silently corrupt the agent's intended prose.
		if len(rest) == 0 || rest[0] == '\n' || rest[0] == '\r' {
			body = strings.TrimLeft(rest, " \t\n\r")
		}
	}
	// Trim trailing whitespace so a roundtrip (parse → render) doesn't keep
	// accumulating a blank line on every cycle. renderMemoryFile re-adds the
	// single terminating newline as needed.
	return strings.TrimRight(body, " \t\n\r")
}

// memoryFrontmatter is the on-disk YAML schema for memory files. yaml.Marshal
// handles quoting and escaping for values containing YAML-significant chars
// (colons, quotes, brackets) — interpolating m.Description raw into the
// frontmatter would let a description like "prod-db: data dir moved" turn
// the file into invalid YAML and break downstream consumers.
//
// The Deleted field is set to true by the memory-writer subagent when it is
// asked to remove a memory (Action: delete <slug>). IngestFromDisk uses that
// marker to delete the corresponding DB row and clean up both the bare
// `<name>.md` tombstone and any legacy `<id>-<name>.md` snapshot.
type memoryFrontmatter struct {
	Name         string `yaml:"name"`
	Description  string `yaml:"description,omitempty"`
	Type         string `yaml:"type,omitempty"`
	Scope        string `yaml:"scope,omitempty"`
	IncidentUUID string `yaml:"incident_uuid,omitempty"`
	CreatedBy    string `yaml:"created_by,omitempty"`
	Evidence     string `yaml:"evidence,omitempty"`
	Claim        string `yaml:"claim,omitempty"`
	EvidenceNote string `yaml:"evidence_note,omitempty"`
	Deleted      bool   `yaml:"deleted,omitempty"`
}

// renderMemoryFile produces the full markdown body for a single memory file.
// YAML frontmatter contains the metadata subagent searchers will surface.
func renderMemoryFile(m database.Memory) string {
	fm := memoryFrontmatter{
		Name: m.Name,
		// Flatten newlines so the frontmatter stays single-line per field —
		// downstream consumers read the rendered file and a single-line
		// description keeps each entry on one indexable row.
		Description:  strings.ReplaceAll(m.Description, "\n", " "),
		Type:         m.Type,
		Scope:        m.Scope,
		IncidentUUID: m.IncidentUUID,
		CreatedBy:    m.CreatedBy,
		Evidence:     m.Evidence,
		Claim:        m.Claim,
		EvidenceNote: strings.ReplaceAll(m.EvidenceNote, "\n", " "),
	}
	yamlBytes, err := yaml.Marshal(fm)
	if err != nil {
		// Defensive fallback — yaml.Marshal of a flat struct of strings
		// shouldn't fail in practice. Log so we notice if it ever does.
		slog.Warn("failed to marshal memory frontmatter, falling back to minimal", "name", m.Name, "err", err)
		yamlBytes = []byte(fmt.Sprintf("name: %q\ntype: %q\nscope: %q\n", m.Name, m.Type, m.Scope))
	}

	var b strings.Builder
	b.WriteString("---\n")
	b.Write(yamlBytes)
	b.WriteString("---\n\n")
	fmt.Fprintf(&b, "# %s\n\n", m.Name)
	fmt.Fprintf(&b, "%s\n\n", m.Description)
	if strings.TrimSpace(m.Body) != "" {
		b.WriteString(m.Body)
		if !strings.HasSuffix(m.Body, "\n") {
			b.WriteString("\n")
		}
	}
	return b.String()
}

// limitManifestEntries picks the entries for a scope's manifest, newest
// first inside each type: feedback first (operator instructions about how the
// agent must work), at most manifestMaxFeedbackEntries of it, then facts up to
// max. Fact slots that no fact needs go back to feedback. Feedback also comes
// first in the result, so renderManifest's line and byte caps cut facts
// before feedback. Excluded entries are counted in truncated; their files
// remain on disk — only the manifest is trimmed.
func limitManifestEntries(entries []database.Memory, max int) (limited []database.Memory, truncated int) {
	sorted := make([]database.Memory, len(entries))
	copy(sorted, entries)
	sort.SliceStable(sorted, func(i, j int) bool {
		return manifestRank(sorted[i]).After(manifestRank(sorted[j]))
	})
	var feedback, facts []database.Memory
	for _, m := range sorted {
		if m.Type == MemoryTypeFeedback {
			feedback = append(feedback, m)
		} else {
			facts = append(facts, m)
		}
	}

	nFeedback := min(len(feedback), manifestMaxFeedbackEntries, max)
	nFacts := min(len(facts), max-nFeedback)
	nFeedback = min(len(feedback), max-nFacts)

	limited = append(feedback[:nFeedback:nFeedback], facts[:nFacts]...)
	return limited, len(entries) - len(limited)
}

// RenderMemoryManifest renders the manifest of one scope from the database
// (the same rules as the on-disk MEMORY.md: feedback first, 150 entries, line
// and byte caps). Returns "" when the scope has no memories or the read fails.
func RenderMemoryManifest(db *gorm.DB, scope string) string {
	if db == nil || scope == "" {
		return ""
	}
	var entries []database.Memory
	if err := db.Select("id", "scope", "name", "type", "description", "evidence", "updated_at", "last_used_at").
		Where("scope = ?", scope).Find(&entries).Error; err != nil {
		slog.Debug("memory manifest: list memories", "scope", scope, "err", err)
		return ""
	}
	if len(entries) == 0 {
		return ""
	}
	limited, truncated := limitManifestEntries(entries, manifestMaxEntriesPerScope)
	manifest := renderManifest(scope, limited)
	if truncated > 0 {
		manifest += fmt.Sprintf("<!-- truncated: %d more entries not shown -->\n", truncated)
	}
	return manifest
}

// renderManifest builds the per-scope MEMORY.md table. Hard-capped at
// manifestMaxLines / manifestMaxBytes — the manifest is injected into prompts,
// so it MUST stay small even as memory accumulates. When an entry would push
// the manifest past either cap, we stop and emit a truncation marker telling
// the agent to use memory.search for the rest.
func renderManifest(scope string, entries []database.Memory) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Memory Manifest — scope: %s\n\n", scope)
	if len(entries) == 0 {
		b.WriteString("_No memories yet._\n")
		return b.String()
	}
	b.WriteString("| name | type | evidence | description |\n")
	b.WriteString("| --- | --- | --- | --- |\n")

	header := b.Len()
	emitted := 0
	truncated := 0

	for _, m := range entries {
		// Inline pipes break Markdown table parsing; replace with bullets.
		desc := strings.ReplaceAll(strings.ReplaceAll(m.Description, "\n", " "), "|", "·")
		evidence := m.Evidence
		if evidence == "" {
			evidence = MemoryEvidenceUnverified
		}
		row := fmt.Sprintf("| `%s` | %s | %s | %s |\n", m.Name, m.Type, evidence, desc)
		// linesEmitted = header table (2 lines: header + separator) + rows so far.
		linesEmitted := 2 + emitted
		if linesEmitted+1 > manifestMaxLines || b.Len()+len(row) > manifestMaxBytes {
			truncated = len(entries) - emitted
			break
		}
		b.WriteString(row)
		emitted++
	}

	if truncated > 0 {
		fmt.Fprintf(&b, "\n_… %d more memories truncated. Find them with memory.search._\n", truncated)
	}

	// If the table never emitted a row (e.g., header alone exceeded the cap),
	// keep at least the header for diagnostic clarity.
	if b.Len() == header {
		b.WriteString("_Manifest exceeded byte cap; find memories with memory.search._\n")
	}

	return b.String()
}

// removeStaleFilesInRoot deletes regular files in the pinned scope root whose
// names are not in keep. Symlinks and any other non-regular entries are also
// purged — they have no business being there and the agent could swap a real
// file for one between syncs. Subdirectories are left alone (we don't expect
// nested layout inside a scope dir, and RemoveAll on an unknown subdirectory
// could destroy operator state we don't recognize).
//
// All path lookups go through *os.Root so a symlink at any component cannot
// redirect Remove() to a target outside the scope directory.
func removeStaleFilesInRoot(scopeRoot *os.Root, keep map[string]bool) error {
	dir, err := scopeRoot.Open(".")
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	if closeErr := dir.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		if !keep[e.Name()] {
			// scopeRoot.Remove on a symlink unlinks the symlink itself
			// (not its target). This is the safe operation here — we want
			// to drop the planted link without touching whatever it points
			// at, which may be an API-owned file outside the memory tree.
			if err := scopeRoot.Remove(e.Name()); err != nil {
				slog.Warn("failed to remove stale memory file", "file", e.Name(), "err", err)
			}
		}
	}
	return nil
}

// removeStaleScopesInRoot deletes scope directories no longer present in keep.
// Entries that aren't directories (e.g. an agent-planted symlink at a scope
// path) are purged too so a future sync can recreate the slot from scratch.
// All operations go through *os.Root.
func removeStaleScopesInRoot(root *os.Root, keep map[string]bool) error {
	dir, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, err := dir.ReadDir(-1)
	if closeErr := dir.Close(); closeErr != nil && err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		name := e.Name()
		if keep[name] {
			continue
		}
		if !e.IsDir() {
			// A non-directory at scope-root level (e.g. an agent-planted
			// symlink or stray file) gets cleaned up — Remove unlinks the
			// entry itself without following any symlink target.
			if err := root.Remove(name); err != nil {
				slog.Warn("failed to remove stale scope entry", "name", name, "err", err)
			}
			continue
		}
		if err := root.RemoveAll(name); err != nil {
			slog.Warn("failed to remove stale scope dir", "dir", name, "err", err)
		}
	}
	return nil
}

// SystemSettingMemoryDiskIngestedAt marks that the one-time import of on-disk
// memory files ran (gateway knowledge tools replaced the memory-writer
// subagent; the directory is a read-only mirror from then on).
const SystemSettingMemoryDiskIngestedAt = "memory_disk_ingested_at"

// diskIngester is the slice of MemoryService IngestDiskMemoriesOnce needs.
type diskIngester interface {
	IngestFromDisk(ctx context.Context) error
}

// IngestDiskMemoriesOnce runs IngestFromDisk once per install, before the
// first SyncMemoryFiles of this version, so memory files edited by hand reach
// the database instead of being overwritten. A failure is logged and retried
// on the next start.
//
// It returns false when the import has not completed; the caller must then
// not sync the memory files, because the sync deletes files with no row.
func IngestDiskMemoriesOnce(m diskIngester) bool {
	if database.HasSystemSetting(SystemSettingMemoryDiskIngestedAt) {
		return true
	}
	if err := m.IngestFromDisk(context.Background()); err != nil {
		slog.Error("one-time import of memory files failed; the memory files are not synced and the import runs again on next start", "err", err)
		return false
	}
	if err := database.SetSystemSetting(SystemSettingMemoryDiskIngestedAt, time.Now().UTC().Format(time.RFC3339)); err != nil {
		slog.Error("failed to record the one-time memory file import; it runs again on next start", "err", err)
		return false
	}
	slog.Info("imported memory files from disk once; the memory directory is a read-only mirror from now on")
	return true
}

// memoryImportBackupDir is the sibling of the memory dir that holds the copy
// made before the one-time import.
const memoryImportBackupDir = "memory-import-backup"

// backupMemoryDirOnce copies the regular .md files of memoryDir (one level of
// scope dirs) to <parent>/memory-import-backup, unless that dir exists. A
// missing memory dir is not an error. Symlinks and other non-regular files
// are skipped, so a planted entry cannot block the import.
func backupMemoryDirOnce(memoryDir string) error {
	dst := filepath.Join(filepath.Dir(memoryDir), memoryImportBackupDir)
	if _, err := os.Stat(dst); err == nil {
		return nil
	}
	root, err := os.OpenRoot(memoryDir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	defer func() { _ = root.Close() }()
	tmp := dst + ".tmp"
	_ = os.RemoveAll(tmp)
	scopes, err := readDirFromRoot(root, ".")
	if err != nil {
		return err
	}
	copied := 0
	for _, sc := range scopes {
		if !sc.IsDir() || !validMemoryName(sc.Name()) {
			continue
		}
		files, err := readDirFromRoot(root, sc.Name())
		if err != nil {
			return err
		}
		for _, f := range files {
			if !f.Type().IsRegular() || !strings.HasSuffix(f.Name(), ".md") {
				continue
			}
			data, ok := readMemoryFileFromRoot(root, filepath.Join(sc.Name(), f.Name()))
			if !ok {
				continue
			}
			if err := os.MkdirAll(filepath.Join(tmp, sc.Name()), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(tmp, sc.Name(), f.Name()), data, 0o644); err != nil {
				return err
			}
			copied++
		}
	}
	if copied == 0 {
		return nil
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	slog.Info("copied the memory files before the one-time import", "dir", dst, "files", copied)
	return nil
}
