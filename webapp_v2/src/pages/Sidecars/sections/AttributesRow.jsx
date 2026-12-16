import { useState } from 'react'
import { Group, Text } from '@mantine/core'
import { Award, SquarePen } from 'lucide-react'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import { isProfileAttribute, labelForManagedAttribute } from '@/features/ProtectionProfiles/constants'
import { usesConfigFile } from '../config'
import { attributesKnown } from '../packRules'
import AttributesModal from './AttributesModal'

/**
 * The value side of the Attributes row. A rule tagged with one of these runs
 * on the sidecar's listeners. A sidecar with no listener has nowhere to carry
 * one; a sidecar running its file runs only its file's rules.
 */
export default function AttributesRow({ sidecar, editable }) {
  const [editing, setEditing] = useState(false)
  const known = attributesKnown(sidecar)
  const attributes = known ? sidecar.attributes : []
  const listeners = sidecar.configuration?.listeners?.length ?? 0
  const fileMode = usesConfigFile(sidecar)

  return (
    <>
      {!known && listeners > 0 ? (
        <Text size="sm" c="dimmed">
          Could not be read
        </Text>
      ) : attributes.length === 0 ? (
        <Text size="sm" c="dimmed">
          {listeners === 0 ? 'Add a listener first' : 'None'}
        </Text>
      ) : (
        <Group gap={6}>
          {attributes.map((name) =>
            isProfileAttribute(name) ? (
              <Badge key={name} tag chip variant="light" color="indigo" icon={<Award size={12} aria-hidden="true" />}>
                {labelForManagedAttribute(name)}
              </Badge>
            ) : (
              <Badge key={name} tag chip variant="light" color="gray">
                {name}
              </Badge>
            ),
          )}
        </Group>
      )}
      {fileMode && attributes.length > 0 && (
        <Text size="xs" c="dimmed">
          Not applied: this Sidecar runs its config file.
        </Text>
      )}
      {editable && known && listeners > 0 && (
        <Button variant="subtle" size="sm" leftSection={<SquarePen size={14} />} onClick={() => setEditing(true)}>
          Edit
        </Button>
      )}
      <AttributesModal opened={editing} sidecar={sidecar} onClose={() => setEditing(false)} />
    </>
  )
}
