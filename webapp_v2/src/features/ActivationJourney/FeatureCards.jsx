import { Group, Image, Paper, SimpleGrid, Stack, Text, Title } from '@mantine/core'
import { Check, ShieldCheck, VenetianMask } from 'lucide-react'
import Avatar from '@/components/Avatar'
import Badge from '@/components/Badge'
import Button from '@/components/Button'

function FeatureIcon({ card }) {
  if (card.enabled) {
    return (
      <Avatar size="lg" tile color="green" variant="light">
        <Check size={20} aria-hidden="true" />
      </Avatar>
    )
  }
  if (card.feature === 'ai-analyzer') {
    return (
      <Avatar size="lg" tile color="gray" variant="light">
        <Image src="/icons/ai-analyser-icon.svg" alt="" w={15} h={15} />
      </Avatar>
    )
  }
  const Icon = card.feature === 'guardrails' ? ShieldCheck : VenetianMask
  const color = card.locked ? 'gray' : card.feature === 'guardrails' ? 'indigo' : 'violet'
  return (
    <Avatar size="lg" tile color={color} variant={card.locked ? 'light' : 'filled'}>
      <Icon size={20} aria-hidden="true" />
    </Avatar>
  )
}

// The three feature cards from buildCards.
export default function FeatureCards({ cards, onCta }) {
  return (
    <SimpleGrid cols={{ base: 1, sm: 3 }} spacing="lg">
      {cards.map((card) => (
        <Paper key={card.feature} withBorder p="lg">
          <Stack gap="md" h="100%">
            <Group justify="space-between" align="flex-start">
              <FeatureIcon card={card} />
              {card.badge && (
                <Badge variant="light" color={card.badge.color} tag chip>
                  {card.badge.label}
                </Badge>
              )}
            </Group>
            <Stack gap={4} flex={1}>
              <Title order={4} c={card.locked ? 'dimmed' : undefined}>
                {card.title}
              </Title>
              <Text size="sm" c="dimmed">
                {card.description}
              </Text>
            </Stack>
            <Button variant="secondary" fullWidth onClick={() => onCta(card)}>
              {card.cta.label}
            </Button>
          </Stack>
        </Paper>
      ))}
    </SimpleGrid>
  )
}
