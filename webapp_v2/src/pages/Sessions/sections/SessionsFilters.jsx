import { useState } from 'react'
import { Group } from '@mantine/core'
import { Blocks, CheckCheck, CircleDot, Rotate3d, Search, Ticket, User } from 'lucide-react'
import AsyncValueFilter from '@/components/AsyncValueFilter'
import Button from '@/components/Button'
import DatePickerInput from '@/components/DatePickerInput'
import TextInput from '@/components/TextInput'
import ValueFilter from '@/components/ValueFilter'
import { usePaginatedConnections } from '@/hooks/usePaginatedConnections'
import { showSnackbar } from '@/utils/snackbar'
import { dayToIso, inputTooLong, isLiveFilter, isoToDay } from '../helpers'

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
// `clear` is the Clear filters button: it wraps with the filters, never off the page.
export default function SessionsFilters({ filters, setFilters, users, clear }) {
  const roles = usePaginatedConnections({ pageSize: 50 })
  const live = isLiveFilter(filters)
  const userEmail = users.find((u) => u.id === filters.user)?.email ?? (filters.user ? filters.user : null)

  return (
    <Group gap="sm" wrap="wrap">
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
      {clear}
    </Group>
  )
}
