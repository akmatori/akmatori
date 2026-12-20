import type { Proposal } from '../../types';

// AutoApprovalBadge marks a proposal that was handled without an operator.
// An automatic attempt can also fail or find a changed target; while it runs,
// the status badge says so.
export default function AutoApprovalBadge({ proposal }: { proposal: Proposal }) {
  if (proposal.approved_by !== 'auto' || proposal.status === 'applying') return null;
  return (
    <span className="badge badge-purple">
      {proposal.status === 'approved' ? 'Auto-approved' : 'Auto-approve tried'}
    </span>
  );
}
