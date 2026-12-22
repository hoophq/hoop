import { sessionsService } from '@/services/sessions'

// The gateway answers at most 100 sessions per page (models.MaxSessionListLimit).
export const MAX_PAGE_SIZE = 100
// It refuses an offset above 10,000 (models.MaxSessionListOffset).
export const MAX_OFFSET = 10000
export const canPage = (hasNextPage, loaded) => Boolean(hasNextPage) && loaded <= MAX_OFFSET

export async function readWindow(filters, size, { count = 'none' } = {}) {
  const pages = []
  for (let offset = 0; offset < size; offset += MAX_PAGE_SIZE) {
    pages.push(
      sessionsService.list({
        ...filters,
        limit: Math.min(MAX_PAGE_SIZE, size - offset),
        offset,
        count: offset === 0 ? count : 'none',
      }),
    )
  }
  const answers = (await Promise.all(pages)).map((r) => r.data ?? {})
  return {
    sessions: answers.flatMap((a) => a.data ?? []),
    hasNextPage: Boolean(answers.at(-1)?.has_next_page),
    total: answers[0]?.total ?? null,
  }
}

export async function fetchSessionsByIds(ids) {
  const answers = await Promise.allSettled(ids.map((id) => sessionsService.get(id)))
  const sessions = []
  const failed = []
  answers.forEach((answer, i) => {
    const session = answer.status === 'fulfilled' ? answer.value?.data : null
    if (session?.id) sessions.push(session)
    else failed.push(ids[i])
  })
  return { sessions, failed }
}

export async function eachLimited(items, limit, task) {
  let next = 0
  const worker = async () => {
    while (next < items.length) {
      const item = items[next++]
      await task(item)
    }
  }
  await Promise.all(Array.from({ length: Math.min(limit, items.length) }, worker))
}
