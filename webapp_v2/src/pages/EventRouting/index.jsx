import { useEffect } from "react"
import { useNavigate } from "react-router-dom"
import { Group, Stack, Text, Title } from "@mantine/core"
import { Plus } from "lucide-react"
import Button from "@/components/Button"
import Tabs from "@/components/Tabs"
import PageLoader from "@/components/PageLoader"
import { useEventRoutingStore } from "./store"
import SubscriptionsTab from "./components/SubscriptionsTab"
import EventCatalogTab from "./components/EventCatalogTab"
import EventDetailModal from "./components/EventDetailModal"

export default function EventRouting() {
  const navigate = useNavigate()

  const { subscriptions, catalog, activeTab, setActiveTab, fetchAll } =
    useEventRoutingStore()

  const loading =
    subscriptions.status === "loading" || catalog.status === "loading"

  useEffect(() => {
    fetchAll()
  }, [fetchAll])

  if (subscriptions.status === "error") {
    return (
      <PageLoader
        error
        h={300}
        message="Failed to load Event Routing subscriptions."
        description={subscriptions.error}
      />
    )
  }

  const goToCreate = () => navigate("/features/event-routing/new")
  // The empty Subscriptions tab shows its own create button.
  const showCreate =
    loading || subscriptions.data.length > 0 || activeTab !== "subscriptions"

  return (
    <>
      <EventDetailModal />

      <Stack gap="xl">
        <Group justify="space-between" align="flex-start">
          <Stack gap="sm">
            <Title order={1}>Event Routing</Title>
            <Text size="md" c="dimmed">
              Route platform events to runbooks as audited sessions.
            </Text>
          </Stack>
          {showCreate && (
            <Button pill leftSection={<Plus size={16} />} onClick={goToCreate}>
              Create subscription
            </Button>
          )}
        </Group>

        {loading ? (
          <PageLoader h={400} />
        ) : (
          <Tabs value={activeTab} onChange={setActiveTab}>
            <Tabs.List aria-label="Event Routing tabs">
              <Tabs.Tab value="subscriptions">Subscriptions</Tabs.Tab>
              <Tabs.Tab value="catalog">Event catalog</Tabs.Tab>
            </Tabs.List>

            <Tabs.Panel value="subscriptions" pt="md">
              <SubscriptionsTab onOpenCreate={goToCreate} />
            </Tabs.Panel>
            <Tabs.Panel value="catalog" pt="md">
              <EventCatalogTab />
            </Tabs.Panel>
          </Tabs>
        )}
      </Stack>
    </>
  )
}
