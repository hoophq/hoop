import { useState } from 'react'
import { Group, HoverCard, Image, Indicator, Stack, Text, ThemeIcon } from '@mantine/core'
import { Radio } from 'lucide-react'
import ActionIcon from '@/components/ActionIcon'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import List from '@/components/List'
import Modal from '@/components/Modal'
import { activeFeatures } from '../features'

function FeatureTile({ feature }) {
  if (feature.image) {
    return (
      <ThemeIcon variant="default" size={24}>
        <Image src={feature.image} alt="" w={16} h={16} />
      </ThemeIcon>
    )
  }
  const Icon = feature.icon
  return (
    <ThemeIcon color={feature.color} size={24}>
      <Icon size={16} aria-hidden />
    </ThemeIcon>
  )
}

function FeaturesModal({ opened, onClose, role }) {
  const features = activeFeatures(role)
  return (
    <Modal opened={opened} onClose={onClose} size={480} title="Features Active">
      <Stack gap="lg">
        <Text size="sm" c="dimmed">
          The following features are active and will affect this session.
        </Text>
        {features.length ? (
          <List>
            {features.map((feature) => (
              <List.Row key={feature.id}>
                <List.Cell>
                  <Group gap="sm" wrap="nowrap" align="flex-start">
                    <FeatureTile feature={feature} />
                    <Stack gap={2}>
                      <Text fw={600}>{feature.name}</Text>
                      <Text size="xs" c="dimmed">
                        {feature.description}
                      </Text>
                    </Stack>
                  </Group>
                </List.Cell>
              </List.Row>
            ))}
          </List>
        ) : (
          <Text size="sm" c="dimmed">
            No features active for this session.
          </Text>
        )}
        <Group justify="flex-end">
          <Button variant="secondary" onClick={onClose}>
            Close
          </Button>
        </Group>
      </Stack>
    </Modal>
  )
}

export default function FeaturesIndicator({ role }) {
  const [opened, setOpened] = useState(false)
  const features = activeFeatures(role)
  if (!features.length && !opened) return null

  return (
    <>
      {features.length > 0 && (
        <HoverCard width={300} position="bottom-start">
          <HoverCard.Target>
            <Indicator size={8} offset={4} color="green" processing={false}>
              <ActionIcon
                variant="subtle"
                color="gray"
                size="sm"
                aria-label={`Features active on this resource role: ${features.map((f) => f.name).join(', ')}. Open details`}
                onClick={() => setOpened(true)}
              >
                <Radio size={16} />
              </ActionIcon>
            </Indicator>
          </HoverCard.Target>
          <HoverCard.Dropdown>
            <List>
              {features.map((feature) => (
                <List.Row key={feature.id}>
                  <List.Cell>
                    <Group gap="sm" wrap="nowrap">
                      <FeatureTile feature={feature} />
                      <Text size="sm" fw={500}>
                        {feature.name}
                      </Text>
                    </Group>
                  </List.Cell>
                  <List.Cell>
                    <Badge variant="active">Active</Badge>
                  </List.Cell>
                </List.Row>
              ))}
            </List>
          </HoverCard.Dropdown>
        </HoverCard>
      )}
      <FeaturesModal opened={opened} onClose={() => setOpened(false)} role={role} />
    </>
  )
}
