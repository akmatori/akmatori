package services

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/akmatori/akmatori/internal/database"
	"gorm.io/gorm"
)

// RunbookService manages runbook CRUD and file synchronization
type RunbookService struct {
	db          *gorm.DB
	runbooksDir string
	syncMu      sync.Mutex // serializes SyncRunbookFiles calls
	// writeMu serializes every write of a title, so the title check of an
	// automatic write holds until its row is stored.
	writeMu sync.Mutex
}

// NewRunbookService creates a new runbook service
func NewRunbookService(dataDir string) *RunbookService {
	dir := filepath.Join(dataDir, "runbooks")
	// Ensure directory exists
	if err := os.MkdirAll(dir, 0755); err != nil {
		slog.Warn("failed to create runbooks directory", "dir", dir, "err", err)
	}
	return &RunbookService{
		db:          database.GetDB(),
		runbooksDir: dir,
	}
}

// ErrRunbookTitleTaken is returned when a writer without an operator would
// give a runbook the title of another one.
var ErrRunbookTitleTaken = errors.New("another runbook has this title")

// runbookTitleTaken reports whether a runbook other than exceptID (0 = none)
// has the title. Titles are compared as they are stored (trimmed), in any case.
func runbookTitleTaken(db *gorm.DB, title string, exceptID uint) (bool, error) {
	var titles []string
	if err := db.Model(&database.Runbook{}).Where("id <> ?", exceptID).Pluck("title", &titles).Error; err != nil {
		return false, fmt.Errorf("check runbook titles: %w", err)
	}
	title = strings.TrimSpace(title)
	return slices.ContainsFunc(titles, func(t string) bool { return strings.EqualFold(strings.TrimSpace(t), title) }), nil
}

// CreateRunbook creates a new runbook and syncs files
func (s *RunbookService) CreateRunbook(title, content string) (*database.Runbook, error) {
	return s.createRunbook(title, content, false)
}

// CreateRunbookIfTitleFree is CreateRunbook for a writer without an operator:
// a title that another runbook has is ErrRunbookTitleTaken.
func (s *RunbookService) CreateRunbookIfTitleFree(title, content string) (*database.Runbook, error) {
	return s.createRunbook(title, content, true)
}

func (s *RunbookService) createRunbook(title, content string, titleMustBeFree bool) (*database.Runbook, error) {
	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("title cannot be empty")
	}
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("content cannot be empty")
	}

	runbook := &database.Runbook{
		Title:   strings.TrimSpace(title),
		Content: content,
	}
	if err := s.insertRunbook(runbook, titleMustBeFree); err != nil {
		return nil, err
	}

	if err := s.SyncRunbookFiles(); err != nil {
		return nil, fmt.Errorf("runbook created but file sync failed: %w", err)
	}

	return runbook, nil
}

func (s *RunbookService) insertRunbook(runbook *database.Runbook, titleMustBeFree bool) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if titleMustBeFree {
		if taken, err := runbookTitleTaken(s.db, runbook.Title, 0); err != nil {
			return err
		} else if taken {
			return ErrRunbookTitleTaken
		}
	}
	if err := s.db.Create(runbook).Error; err != nil {
		return fmt.Errorf("failed to create runbook: %w", err)
	}
	return nil
}

// UpdateRunbook updates an existing runbook and syncs files
func (s *RunbookService) UpdateRunbook(id uint, title, content string) (*database.Runbook, error) {
	runbook, err := s.saveRunbook(id, title, content)
	if err != nil {
		return nil, err
	}

	if err := s.SyncRunbookFiles(); err != nil {
		return nil, fmt.Errorf("runbook updated but file sync failed: %w", err)
	}

	return runbook, nil
}

func (s *RunbookService) saveRunbook(id uint, title, content string) (*database.Runbook, error) {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	var runbook database.Runbook
	if err := s.db.First(&runbook, id).Error; err != nil {
		return nil, fmt.Errorf("runbook not found")
	}

	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("title cannot be empty")
	}
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("content cannot be empty")
	}

	runbook.Title = strings.TrimSpace(title)
	runbook.Content = content
	if err := s.db.Save(&runbook).Error; err != nil {
		return nil, fmt.Errorf("failed to update runbook: %w", err)
	}
	return &runbook, nil
}

// ErrRunbookChanged is returned when a runbook is not the one the caller read:
// it was changed in the meantime or is gone.
var ErrRunbookChanged = errors.New("runbook was changed or no longer exists")

// UpdateRunbookIfUnchanged is UpdateRunbook for a writer without an operator:
// it writes only while the row still has the title and content of read. The
// condition is in the UPDATE, so an edit in the meantime wins. A title that
// another runbook has is ErrRunbookTitleTaken.
func (s *RunbookService) UpdateRunbookIfUnchanged(read *database.Runbook, title, content string) (*database.Runbook, error) {
	if strings.TrimSpace(title) == "" {
		return nil, fmt.Errorf("title cannot be empty")
	}
	if strings.TrimSpace(content) == "" {
		return nil, fmt.Errorf("content cannot be empty")
	}

	if err := s.replaceRunbook(read, title, content); err != nil {
		return nil, err
	}

	if err := s.SyncRunbookFiles(); err != nil {
		return nil, fmt.Errorf("runbook updated but file sync failed: %w", err)
	}

	return s.GetRunbook(read.ID)
}

func (s *RunbookService) replaceRunbook(read *database.Runbook, title, content string) error {
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	if taken, err := runbookTitleTaken(s.db, title, read.ID); err != nil {
		return err
	} else if taken {
		return ErrRunbookTitleTaken
	}
	res := s.db.Model(&database.Runbook{}).
		Where("id = ? AND title = ? AND content = ?", read.ID, read.Title, read.Content).
		Updates(map[string]interface{}{"title": strings.TrimSpace(title), "content": content})
	if res.Error != nil {
		return fmt.Errorf("failed to update runbook: %w", res.Error)
	}
	if res.RowsAffected == 0 {
		return fmt.Errorf("%w: %d", ErrRunbookChanged, read.ID)
	}
	return nil
}

// DeleteRunbook deletes a runbook and syncs files
func (s *RunbookService) DeleteRunbook(id uint) error {
	result := s.db.Delete(&database.Runbook{}, id)
	if result.Error != nil {
		return fmt.Errorf("failed to delete runbook: %w", result.Error)
	}
	if result.RowsAffected == 0 {
		return fmt.Errorf("runbook not found")
	}

	if err := s.SyncRunbookFiles(); err != nil {
		return fmt.Errorf("runbook deleted but file sync failed: %w", err)
	}

	return nil
}

// GetRunbook retrieves a single runbook by ID
func (s *RunbookService) GetRunbook(id uint) (*database.Runbook, error) {
	var runbook database.Runbook
	if err := s.db.First(&runbook, id).Error; err != nil {
		return nil, fmt.Errorf("runbook not found")
	}
	return &runbook, nil
}

// ListRunbooks retrieves all runbooks ordered by title
func (s *RunbookService) ListRunbooks() ([]database.Runbook, error) {
	var runbooks []database.Runbook
	if err := s.db.Order("title asc").Find(&runbooks).Error; err != nil {
		return nil, fmt.Errorf("failed to list runbooks: %w", err)
	}
	return runbooks, nil
}

// slugify converts a title to a filename-safe slug
func slugify(title string) string {
	// Convert to lowercase
	s := strings.ToLower(title)
	// Replace non-alphanumeric characters with hyphens
	re := regexp.MustCompile(`[^a-z0-9]+`)
	s = re.ReplaceAllString(s, "-")
	// Trim leading/trailing hyphens
	s = strings.Trim(s, "-")
	// Limit length
	if len(s) > 100 {
		s = s[:100]
		// Don't end on a hyphen
		s = strings.TrimRight(s, "-")
	}
	if s == "" {
		s = "runbook"
	}
	return s
}

// SyncRunbookFiles writes all runbooks as markdown files and removes stale ones.
// It is serialized by a mutex to prevent concurrent syncs from racing.
func (s *RunbookService) SyncRunbookFiles() error {
	s.syncMu.Lock()
	defer s.syncMu.Unlock()

	// Ensure directory exists
	if err := os.MkdirAll(s.runbooksDir, 0755); err != nil {
		return fmt.Errorf("failed to create runbooks directory: %w", err)
	}

	// Get all runbooks from DB
	var runbooks []database.Runbook
	if err := s.db.Find(&runbooks).Error; err != nil {
		return fmt.Errorf("failed to query runbooks: %w", err)
	}

	// Build set of expected filenames
	expectedFiles := make(map[string]bool)
	for _, rb := range runbooks {
		filename := fmt.Sprintf("%d-%s.md", rb.ID, slugify(rb.Title))
		expectedFiles[filename] = true

		// Write the file
		content := fmt.Sprintf("# %s\n\n%s\n", rb.Title, rb.Content)
		filePath := filepath.Join(s.runbooksDir, filename)
		if err := writeFileAtomic(filePath, []byte(content), 0644); err != nil {
			return fmt.Errorf("failed to write runbook file %s: %w", filename, err)
		}
	}

	// Remove files that no longer correspond to any runbook
	entries, err := os.ReadDir(s.runbooksDir)
	if err != nil {
		return fmt.Errorf("failed to read runbooks directory: %w", err)
	}

	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		if !expectedFiles[entry.Name()] {
			filePath := filepath.Join(s.runbooksDir, entry.Name())
			if err := os.Remove(filePath); err != nil {
				slog.Warn("failed to remove stale runbook file", "file", entry.Name(), "err", err)
			}
		}
	}

	return nil
}
