import BulkEditor from './components/BulkEditor'
import { inventoryStatus } from './csv'
import { plural } from './resources'
import { useProvisioningStore } from './store'

const FIELDS = [
  { key: 'host', label: 'Host', csv: 'host' },
  { key: 'port', label: 'Port', csv: 'port' },
]

const initialOf = ({ host, port }) => ({ host, port })

export default function Inventory({ resources, onBack }) {
  const saveInventory = useProvisioningStore((s) => s.saveInventory)
  return (
    <BulkEditor
      title="Edit inventory"
      description={`Change the host and port of ${plural(resources.length, 'Resource')}. Name and type cannot be changed here.`}
      resources={resources}
      fields={FIELDS}
      initialOf={initialOf}
      statusOf={inventoryStatus}
      onSave={saveInventory}
      onBack={onBack}
    />
  )
}
