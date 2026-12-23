import { useEffect, useState } from 'react'
import PageLoader from '@/components/PageLoader'
import AdminAccounts from './AdminAccounts'
import Hub from './Hub'
import Inventory from './Inventory'
import Job from './Job'
import Roles from './Roles'
import { useProvisioningStore } from './store'

const HUB = { name: 'hub' }

export default function Provisioning() {
  const loaded = useProvisioningStore((s) => s.loaded)
  const error = useProvisioningStore((s) => s.error)
  const fetchResources = useProvisioningStore((s) => s.fetchResources)
  const startPlan = useProvisioningStore((s) => s.startPlan)
  const [screen, setScreen] = useState(HUB)
  const [filters, setFilters] = useState({ tab: 'inventory', search: '', page: 1 })
  const [selected, setSelected] = useState(() => new Set())

  useEffect(() => {
    fetchResources()
  }, [fetchResources])

  useEffect(() => {
    window.scrollTo({ top: 0 })
  }, [screen])

  const toHub = () => setScreen(HUB)
  const changeTab = (tab) => {
    setFilters({ tab, search: '', page: 1 })
    setSelected(new Set())
  }

  if (screen.name === 'job') return <Job onBack={toHub} />
  if (screen.name === 'admin') {
    return (
      <AdminAccounts
        resources={screen.resources}
        initialMode={screen.mode}
        onBack={toHub}
        onContinue={() => {
          changeTab('provision')
          toHub()
        }}
      />
    )
  }
  if (screen.name === 'inventory') return <Inventory resources={screen.resources} onBack={toHub} />
  if (screen.name === 'roles') {
    return (
      <Roles
        resources={screen.resources}
        onBack={toHub}
        onProvision={(roles) => {
          startPlan(roles)
          setScreen({ name: 'job' })
        }}
      />
    )
  }

  if (!loaded) {
    return error ? (
      <PageLoader error h={300} message="Failed to load Resources." description={error} />
    ) : (
      <PageLoader h={300} />
    )
  }
  return (
    <Hub
      filters={filters}
      onFilters={(patch) => setFilters((f) => ({ ...f, ...patch }))}
      onTab={changeTab}
      selected={selected}
      onSelected={setSelected}
      onOpen={(name, resources, mode) => setScreen({ name, resources, mode })}
      onOpenJob={() => setScreen({ name: 'job' })}
    />
  )
}
