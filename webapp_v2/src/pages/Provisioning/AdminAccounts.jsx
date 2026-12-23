import { useEffect, useState } from 'react'
import Select from '@/components/Select'
import { useAgentStore } from '@/stores/useAgentStore'
import BulkEditor from './components/BulkEditor'
import { adminStatus } from './csv'
import { defaultAgentId, plural } from './resources'
import { useProvisioningStore } from './store'

const FIELDS = [
  { key: 'username', label: 'Admin user', csv: 'admin_user' },
  { key: 'password', label: 'Password', csv: 'password', secret: true },
]

const initialOf = (r) => (r.admin ? { username: r.admin, password: r.password } : { username: 'admin', password: '' })

export default function AdminAccounts({ resources, initialMode, onBack, onContinue }) {
  const agents = useAgentStore((s) => s.agents)
  const loading = useAgentStore((s) => s.loading)
  const error = useAgentStore((s) => s.error)
  const fetchAgents = useAgentStore((s) => s.fetchAgents)
  const saveAdmins = useProvisioningStore((s) => s.saveAdmins)
  const [picked, setPicked] = useState(null)

  useEffect(() => {
    fetchAgents()
  }, [fetchAgents])

  const agentId = picked ?? defaultAgentId(resources, agents)

  return (
    <BulkEditor
      title="Admin accounts"
      description={`Set the account Hoop uses to provision roles on ${plural(resources.length, 'Resource')}.`}
      resources={resources}
      fields={FIELDS}
      initialOf={initialOf}
      statusOf={adminStatus}
      initialMode={initialMode}
      settings={
        <Select
          label="Agent"
          placeholder={loading ? 'Loading Agents' : 'Select an Agent'}
          error={error ? 'Failed to load Agents.' : undefined}
          data={agents.map((a) => ({
            value: a.id,
            label: `${a.name} (${a.status === 'CONNECTED' ? 'online' : 'offline'})`,
          }))}
          value={agentId || null}
          onChange={setPicked}
          allowDeselect={false}
          w={320}
        />
      }
      canSave={Boolean(agentId)}
      onSave={(queue, onProgress) => saveAdmins(queue, agentId, onProgress)}
      onBack={onBack}
      next={{ label: 'Continue to provision', onClick: onContinue }}
    />
  )
}
