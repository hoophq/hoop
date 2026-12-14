import { Link } from 'react-router-dom'
import { Image, Text } from '@mantine/core'
import Avatar from '@/components/Avatar'
import Badge from '@/components/Badge'
import Button from '@/components/Button'
import SimpleTable from '@/components/SimpleTable'
import Tooltip from '@/components/Tooltip'
import { useConnectionIconGetter } from '@/utils/connectionIcons'
import { configFeatures, usesConfigFile, protocolInfo } from '../config'
import { listenerLabel } from '../listeners'
import FeaturePills from '../components/FeaturePills'
import { SidecarStatusBadge } from '../components/SidecarDetails'

// A fleet row is one line per sidecar, so the lane list cannot grow with the
// sidecar: a relay in front of fifty databases would push every other row off
// the screen. Four protocol icons say what kind of sidecar this is, which is
// what the fleet view answers; the names are one click away in its own table.
const LANES_SHOWN = 4

const AVATAR_SIZE = 24
const ICON_SIZE = 14

// `others` carries the ref and hover handlers Tooltip clones onto its child;
// dropping them is a tooltip that never opens.
function ProtocolAvatar({ protocol, getIcon, ...others }) {
  const info = protocolInfo(protocol)
  // grpc and spanner are not hoop connection types and have no icon of their
  // own; the fallback would show something unrelated, so they show letters.
  return (
    <Avatar size={AVATAR_SIZE} color="gray" variant="light" aria-label={info.label} {...others}>
      {info.subtype ? (
        <Image src={getIcon({ subtype: info.subtype })} alt="" w={ICON_SIZE} h={ICON_SIZE} fit="contain" />
      ) : (
        info.label.slice(0, 2)
      )}
    </Avatar>
  )
}

// The lanes of the configuration the control plane stores for this sidecar. A
// sidecar with none has nothing to serve and refuses to start, so the empty
// cell says that rather than "No listeners".
//
// A released sidecar runs the lanes in its own config file, which the plane
// never sees, so the stored ones are not what it is serving and are not shown
// here as if they were.
function Listeners({ sidecar, getIcon }) {
  const listeners = sidecar.configuration?.listeners ?? []

  if (usesConfigFile(sidecar)) {
    return (
      <Text size="xs" fw={500} c="var(--hoop-text-faint)">
        In its config file
      </Text>
    )
  }
  if (listeners.length === 0) {
    return (
      <Text size="xs" fw={500} c="var(--hoop-text-faint)">
        Not configured
      </Text>
    )
  }
  if (listeners.length === 1) {
    const [listener] = listeners
    const info = protocolInfo(listener.protocol)
    return (
      <Tooltip label={listenerLabel(listener, 0)}>
        <Badge
          tag
          chip
          variant="light"
          color="gray"
          icon={
            info.subtype ? (
              <Image src={getIcon({ subtype: info.subtype })} alt="" w={14} h={14} fit="contain" />
            ) : undefined
          }
        >
          {info.label}
        </Badge>
      </Tooltip>
    )
  }
  const hidden = listeners.length - LANES_SHOWN
  return (
    <Avatar.Group>
      {listeners.slice(0, LANES_SHOWN).map((listener, index) => (
        <Tooltip
          key={`${listenerLabel(listener, index)}-${index}`}
          label={`${listenerLabel(listener, index)} · ${protocolInfo(listener.protocol).label}`}
        >
          <ProtocolAvatar protocol={listener.protocol} getIcon={getIcon} />
        </Tooltip>
      ))}
      {hidden > 0 && (
        <Tooltip label={listeners.slice(LANES_SHOWN).map((l, i) => listenerLabel(l, LANES_SHOWN + i)).join(', ')}>
          <Avatar size={AVATAR_SIZE} color="gray" variant="light" fw={700}>
            {`+${hidden}`}
          </Avatar>
        </Tooltip>
      )}
    </Avatar.Group>
  )
}

export default function SidecarsTable({ sidecars }) {
  const getIcon = useConnectionIconGetter()

  return (
    <SimpleTable legacyStandalone verticalSpacing="md">
      <SimpleTable.Thead>
        <SimpleTable.Tr>
          <SimpleTable.Th>Sidecar</SimpleTable.Th>
          <SimpleTable.Th>Status</SimpleTable.Th>
          <SimpleTable.Th>Source</SimpleTable.Th>
          <SimpleTable.Th>Listeners</SimpleTable.Th>
          <SimpleTable.Th>Policies</SimpleTable.Th>
          <SimpleTable.Th aria-label="Actions" w={96} />
        </SimpleTable.Tr>
      </SimpleTable.Thead>
      <SimpleTable.Tbody>
        {sidecars.map((sidecar) => {
          const features = usesConfigFile(sidecar) ? [] : configFeatures(sidecar.configuration, sidecar.bound_rules)
          return (
            <SimpleTable.Tr key={sidecar.id}>
              {/* A hyphenated name is a legal break point, so a narrower cell
                  splits "payments-sidecar" across two lines. */}
              <SimpleTable.Td miw={190}>
                <Text size="sm" fw={500}>
                  {sidecar.name}
                </Text>
              </SimpleTable.Td>
              <SimpleTable.Td miw={200}>
                <SidecarStatusBadge sidecar={sidecar} />
              </SimpleTable.Td>
              <SimpleTable.Td miw={140}>
                <Badge variant="light" color="gray" fullLabel>
                  {usesConfigFile(sidecar) ? 'Config file' : 'Hoop'}
                </Badge>
              </SimpleTable.Td>
              <SimpleTable.Td>
                <Listeners sidecar={sidecar} getIcon={getIcon} />
              </SimpleTable.Td>
              <SimpleTable.Td miw={150}>
                {usesConfigFile(sidecar) ? (
                  <Text size="xs" fw={500} c="var(--hoop-text-faint)">
                    Not delivered
                  </Text>
                ) : features.length > 0 ? (
                  <FeaturePills compact features={features} />
                ) : (
                  <Text size="xs" fw={500} c="var(--hoop-text-faint)">
                    No policies configured
                  </Text>
                )}
              </SimpleTable.Td>
              <SimpleTable.Td>
                <Button
                  variant="subtle"
                  size="sm"
                  component={Link}
                  to={`/sidecars/${encodeURIComponent(sidecar.id)}`}
                >
                  Edit
                </Button>
              </SimpleTable.Td>
            </SimpleTable.Tr>
          )
        })}
      </SimpleTable.Tbody>
    </SimpleTable>
  )
}
