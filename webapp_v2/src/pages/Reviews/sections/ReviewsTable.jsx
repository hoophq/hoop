import { Stack, Text } from '@mantine/core'
import Badge from '@/components/Badge'
import SimpleTable from '@/components/SimpleTable'
import { formatRelativeTime } from '@/utils/datetime'
import { STATUS, reviewSource, ruleLabel, statusLabel } from '../helpers'
import classes from './ReviewsTable.module.css'

export default function ReviewsTable({ reviews, sidecarsById, selectedId, onSelect }) {
  return (
    <SimpleTable legacyStandalone>
      <SimpleTable.Thead>
        <SimpleTable.Tr>
          <SimpleTable.Th>Resource</SimpleTable.Th>
          <SimpleTable.Th>Rule</SimpleTable.Th>
          <SimpleTable.Th>Status</SimpleTable.Th>
          <SimpleTable.Th>Filed</SimpleTable.Th>
        </SimpleTable.Tr>
      </SimpleTable.Thead>
      <SimpleTable.Tbody>
        {reviews.map((review) => {
          const source = reviewSource(review, sidecarsById)
          const status = statusLabel(review)
          const rule = ruleLabel(review)
          const live = review.status === STATUS.PENDING || review.status === STATUS.APPROVED
          return (
            <SimpleTable.Tr
              key={review.id}
              onClick={() => onSelect(review)}
              className={classes.row}
              data-selected={review.id === selectedId || undefined}
            >
              <SimpleTable.Td miw={190}>
                <Stack gap={0}>
                  <Text size="sm" fw={600}>
                    {source.resource}
                  </Text>
                  {source.detail && (
                    <Text size="xs" c="dimmed">
                      {source.detail}
                    </Text>
                  )}
                </Stack>
              </SimpleTable.Td>
              <SimpleTable.Td miw={160}>
                <Text size="sm" c={rule ? undefined : 'dimmed'}>
                  {rule ?? '—'}
                </Text>
              </SimpleTable.Td>
              <SimpleTable.Td miw={120}>
                <Stack gap={0} align="flex-start">
                  <Badge variant="light" color={status.color} fullLabel>
                    {status.label}
                  </Badge>
                  {live && review.expires_at && (
                    <Text size="xs" c="dimmed">
                      {`expires ${formatRelativeTime(review.expires_at)}`}
                    </Text>
                  )}
                </Stack>
              </SimpleTable.Td>
              <SimpleTable.Td miw={120}>
                <Text size="sm" c="dimmed">
                  {formatRelativeTime(review.created_at)}
                </Text>
              </SimpleTable.Td>
            </SimpleTable.Tr>
          )
        })}
      </SimpleTable.Tbody>
    </SimpleTable>
  )
}
