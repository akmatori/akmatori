import { useEffect, useState } from 'react';
import { Plus, Wrench } from 'lucide-react';
import LoadingSpinner from '../LoadingSpinner';
import ErrorMessage from '../ErrorMessage';
import ToolFormSection from '../tools/ToolFormSection';
import { useToolManagement } from '../../hooks/useToolManagement';
import { useSSHKeyManagement } from '../../hooks/useSSHKeyManagement';
import EmptyState from '../shared/EmptyState';
import type { PartScope } from './partScope';

interface ToolsSectionProps {
  // The connector whose tool this panel edits or creates.
  scope: PartScope;
}

// ToolsSection is a connector's Configuration tab. A connector holds at
// most one tool (one endpoint, one set of credentials), so the tab shows
// that tool's settings form directly. A connector without a tool (for
// example one with only an alert webhook) shows "Add tool".
export default function ToolsSection({ scope }: ToolsSectionProps) {
  const {
    tools,
    toolTypes,
    loading,
    error,
    setError,
    editingTool,
    isCreating,
    formData,
    setFormData,
    selectedType,
    selectedSchema,
    handleCreate,
    handleEdit,
    handleSave,
    handleCancel: baseHandleCancel,
    updateSetting,
  } = useToolManagement(scope);

  const ssh = useSSHKeyManagement(setError);
  const tool = tools[0] ?? null;

  // Open the tool in the form as soon as it is known: on the first load and
  // after a create. Adjusted during render, not in an effect.
  const [openedID, setOpenedID] = useState<number | null>(null);
  if (tool && !isCreating && openedID !== tool.id) {
    setOpenedID(tool.id);
    ssh.resetKeyForm();
    handleEdit(tool);
  }

  const editingID = editingTool?.id;
  const isSSH = editingTool?.tool_type?.name === 'ssh';
  const { loadSSHKeys } = ssh;
  useEffect(() => {
    if (editingID && isSSH) void loadSSHKeys(editingID);
  }, [editingID, isSSH, loadSSHKeys]);

  // Reset puts the stored values back into the form. editingTool holds the
  // last stored copy (the PUT response after a Save); the list can be older.
  const reset = () => {
    const stored = editingTool ?? tool;
    if (!stored) return;
    ssh.resetKeyForm();
    handleEdit(stored);
  };

  const cancelCreate = () => {
    ssh.resetKeyForm();
    baseHandleCancel();
  };

  if (loading && !editingTool && !isCreating) return <LoadingSpinner />;

  return (
    <div>
      {error && <ErrorMessage message={error} />}

      {isCreating || editingTool ? (
        <ToolFormSection
          isCreating={isCreating}
          title={isCreating ? undefined : 'Configuration'}
          cancelLabel={isCreating ? undefined : 'Reset'}
          formData={formData}
          setFormData={setFormData}
          updateSetting={updateSetting}
          toolTypes={toolTypes}
          selectedType={selectedType}
          selectedSchema={selectedSchema}
          editingToolId={editingTool?.id}
          sshKeys={ssh.sshKeys}
          sshKeysLoading={ssh.sshKeysLoading}
          showAddKey={ssh.showAddKey}
          setShowAddKey={ssh.setShowAddKey}
          newKeyName={ssh.newKeyName}
          setNewKeyName={ssh.setNewKeyName}
          newKeyValue={ssh.newKeyValue}
          setNewKeyValue={ssh.setNewKeyValue}
          newKeyIsDefault={ssh.newKeyIsDefault}
          setNewKeyIsDefault={ssh.setNewKeyIsDefault}
          onAddSSHKey={() => editingTool && ssh.handleAddSSHKey(editingTool.id)}
          onDeleteSSHKey={(keyId) => editingTool && ssh.handleDeleteSSHKey(editingTool.id, keyId)}
          onSetDefaultKey={(keyId) => editingTool && ssh.handleSetDefaultKey(editingTool.id, keyId)}
          getDefaultKey={ssh.getDefaultKey}
          onSave={handleSave}
          onCancel={isCreating ? cancelCreate : reset}
        />
      ) : (
        <div className="space-y-4">
          <EmptyState icon={Wrench} title="No tool yet" description="Add the API access so the agent can reach this system." />
          {toolTypes.length > 0 && (
            <div className="flex justify-center">
              <button onClick={handleCreate} className="btn btn-primary">
                <Plus className="w-4 h-4" />
                Add tool
              </button>
            </div>
          )}
        </div>
      )}
    </div>
  );
}
