import { useEffect, useRef, useState } from 'react'
import { useNavigate } from 'react-router-dom'
import { Group, Popover, Stack } from '@mantine/core'
import { Blocks, CheckCheck, CircleDot, Hash, Rotate3d, Search, Ticket, User, Workflow } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
import DatePickerInput from '@/components/DatePickerInput'
import TextInput from '@/components/TextInput'
import ValueFilter from '@/components/ValueFilter'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { showSnackbar } from '@/utils/snackbar'
import { dayToIso, inputTooLong, isLiveFilter, isoToDay, workflowPath } from '../helpers'

const ID_SEARCH_DELAY_MS = 500

function IdSearchField({ onSearch }) {
  const [draft, setDraft] = useState('')
  const timer = useRef(null)
  const stop = () => {
    clearTimeout(timer.current)
    timer.current = null
  }
  useEffect(() => stop, [])

  return (
    <TextInput
      placeholder="Session IDs, comma separated"
      aria-label="Search Sessions by ID"
      leftSection={<Hash size={16} />}
      w={280}
      value={draft}
      onChange={(e) => {
        const value = e.currentTarget.value
        setDraft(value)
        stop()
        if (!value.trim()) onSearch('')
        else timer.current = setTimeout(() => onSearch(value), ID_SEARCH_DELAY_MS)
      }}
      onKeyDown={(e) => {
        if (e.key !== 'Enter') return
        stop()
        onSearch(draft)
      }}
    />
  )
}

function WorkflowFilter() {
  const navigate = useNavigate()
  const [opened, setOpened] = useState(false)
  const [draft, setDraft] = useState('')
  const id = draft.trim()
  const open = () => {
    if (!id) return
    setOpened(false)
    navigate(workflowPath(id))
  }

  return (
    <Popover opened={opened} onChange={setOpened} position="bottom-start" width={384} withinPortal>
      <Popover.Target>
        <Button
          variant="field"
          leftSection={<Workflow size={16} />}
          onClick={() => {
            setDraft('')
            setOpened((value) => !value)
          }}
        >
          Workflow
        </Button>
      </Popover.Target>
      <Popover.Dropdown p="sm">
        <Stack gap="sm">
          <TextInput
            label="Correlation ID"
            placeholder="agent-run-42"
            leftSection={<Workflow size={16} />}
            value={draft}
            data-autofocus
            onChange={(e) => setDraft(e.currentTarget.value)}
            onKeyDown={(e) => {
              if (e.key === 'Enter') open()
            }}
          />
          <Button disabled={!id} onClick={open}>
            Open Workflow
          </Button>
        </Stack>
      </Popover.Dropdown>
    </Popover>
  )
}

const TYPES = { Custom: 'custom', Database: 'database', Application: 'application' }
const APPROVALS = { Pending: 'PENDING', Approved: 'APPROVED', Rejected: 'REJECTED' }

const labelOf = (map, value) => Object.keys(map).find((k) => map[k] === value) ?? null

// A text field that sets its filter on Enter, as in the legacy list. Its
// caller keys it by `value`, so a change in the URL resets the draft.
function SubmitField({ value, onSubmit, ...props }) {
  const [draft, setDraft] = useState(value ?? '')
  return (
    <TextInput
      value={draft}
      onChange={(e) => setDraft(e.currentTarget.value)}
      onKeyDown={(e) => {
        if (e.key === 'Enter') onSubmit(draft.trim())
      }}
      onBlur={() => {
        if (draft.trim() !== (value ?? '')) onSubmit(draft.trim())
      }}
      {...props}
    />
  )
}

// `filters` is the URL query; `setFilters(patch)` writes it (an empty value removes a key).
// `onSearchIds(text)` runs the ID search, which is not in the URL.
// `clear` is the Clear filters button: it wraps with the filters, never off the page.
export default function SessionsFilters({ filters, setFilters, users, onSearchIds, clear }) {
  const roles = usePaginatedConnections({ pageSize: 50 })
  const live = isLiveFilter(filters)
  const userEmail = users.find((u) => u.id === filters.user)?.email ?? (filters.user ? filters.user : null)

  return (
    <Group gap="sm" wrap="wrap">
      <IdSearchField onSearch={onSearchIds} />
      <SubmitField
        key={`input:${filters.input ?? ''}`}
        placeholder="Search query text, e.g. delete%orders"
        aria-label="Search Sessions by query text"
        title="Searches the query or script of Sessions run from the Web Terminal, Runbooks or hoop exec. Native client Sessions are not searched. Use % as a wildcard."
        leftSection={<Search size={16} />}
        maxLength={256}
        w={280}
        value={filters.input}
        onSubmit={(input) => {
          // maxLength counts characters; the gateway counts UTF-8 bytes.
          if (inputTooLong(input)) {
            showSnackbar({ level: 'error', text: 'Search text must be at most 256 bytes.' })
            return
          }
          setFilters({ input })
        }}
      />
      <Button
        variant="field"
        aria-pressed={live}
        data-filled={live || undefined}
        leftSection={<CircleDot size={14} aria-hidden="true" />}
        onClick={() => setFilters(live ? { status: '', verb: '' } : { status: 'open', verb: 'connect' })}
      >
        Live
      </Button>
      <ValueFilter
        icon={User}
        label="User"
        values={users.map((u) => u.email)}
        selected={userEmail}
        onSelect={(email) => setFilters({ user: users.find((u) => u.email === email)?.id ?? '' })}
        onClear={() => setFilters({ user: '' })}
      />
      <AsyncValueFilter
        icon={Rotate3d}
        label="Resource Role"
        placeholder="Search Resource Roles"
        selected={filters.connection ? { value: filters.connection, label: filters.connection } : null}
        onSelect={(option) => setFilters({ connection: option.label })}
        onClear={() => setFilters({ connection: '' })}
        options={roles.options}
        loading={roles.loading}
        hasMore={roles.hasMore}
        onLoadMore={roles.loadMore}
        searchValue={roles.searchValue}
        onSearchChange={roles.setSearch}
        onOpen={roles.ensureLoaded}
      />
      <ValueFilter
        icon={Blocks}
        label="Type"
        values={Object.keys(TYPES)}
        selected={labelOf(TYPES, filters.type)}
        onSelect={(label) => setFilters({ type: TYPES[label] })}
        onClear={() => setFilters({ type: '' })}
      />
      <ValueFilter
        icon={CheckCheck}
        label="Approval"
        values={Object.keys(APPROVALS)}
        selected={labelOf(APPROVALS, filters['review.status'])}
        onSelect={(label) => setFilters({ 'review.status': APPROVALS[label] })}
        onClear={() => setFilters({ 'review.status': '' })}
      />
      <DatePickerInput
        type="range"
        placeholder="Period"
        aria-label="Period"
        w={240}
        value={[isoToDay(filters.start_date), isoToDay(filters.end_date)]}
        onChange={([start, end]) => {
          if (start && !end) return
          setFilters({ start_date: dayToIso(start, false) ?? '', end_date: dayToIso(end, true) ?? '' })
        }}
      />
      <SubmitField
        key={`jira:${filters.jira_issue_key ?? ''}`}
        placeholder="Jira ticket ID"
        aria-label="Jira ticket ID"
        leftSection={<Ticket size={16} />}
        w={180}
        value={filters.jira_issue_key}
        onSubmit={(key) => setFilters({ jira_issue_key: key })}
      />
      <WorkflowFilter />
      {clear}
    </Group>
  )
}
