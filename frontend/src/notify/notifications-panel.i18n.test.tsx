// @vitest-environment jsdom
/**
 * i18n tests for the notifications panel's own chrome (nocx-dej6.3.8's
 * review, defects 2 and 5).
 *
 * Two shapes, one file:
 *   - the filter axes were built once in the component body, so their labels
 *     and placeholders stayed in the language the panel was mounted in;
 *   - the dropped-notice count was a number concatenated to a fixed phrase,
 *     which in Russian reads "1 уведомлений". A plural key owns the sentence
 *     and the number together.
 */
import { describe, expect, it, beforeEach, afterEach } from 'vitest'
import { fireEvent, render } from '@solidjs/testing-library'
import { NotificationsPanel } from './notifications-panel'
import type { FeedStore } from './feed-store'
import type { NotifyFeedRead, Occurrence } from '../generated/notify.feed.read'
import { setActiveLocale } from '../i18n/locale-model'

function occurrence(over: Partial<Occurrence> = {}): Occurrence {
  return {
    id: 'occ-1',
    at: '2026-08-22T10:00:00Z',
    title: 'build finished',
    body: '',
    titleSegments: [],
    bodySegments: [],
    kind: 'block.finished',
    level: 'success',
    count: 1,
    read: false,
    backendId: 'local',
    sessionId: 'sess-1',
    host: 'localhost',
    run: [],
    runDropped: 0,
    ...over,
  }
}

function store(read: Partial<NotifyFeedRead>): FeedStore {
  const snapshot: NotifyFeedRead = {
    revision: 1,
    unreadCount: 0,
    occurrences: [occurrence()],
    dropped: { count: 0, oldest: '', newest: '' },
    ...read,
  }
  return {
    occurrences: () => snapshot.occurrences,
    visibleOccurrences: () => snapshot.occurrences,
    unreadCount: () => snapshot.unreadCount,
    readKnown: () => true,
    dropped: () => snapshot.dropped,
    markRead: () => {},
    destroy: () => {},
  }
}

function mount(read: Partial<NotifyFeedRead>) {
  const container = document.body.appendChild(document.createElement('div'))
  render(
    () => <NotificationsPanel store={store(read)} canActivate={() => true} onActivate={() => {}} />,
    { container },
  )
  return container
}

beforeEach(() => setActiveLocale('en'))
afterEach(() => {
  document.body.innerHTML = ''
  setActiveLocale('en')
})

describe('the notifications panel speaks the active language', () => {
  it('re-reads the filter axes when the language switches', () => {
    const container = mount({
      occurrences: [occurrence(), occurrence({ id: 'occ-2', host: 'other.example' })],
    })
    expect(container.textContent).toContain('All hosts')
    setActiveLocale('ru')
    expect(container.textContent).toContain('Все хосты')
  })

  it('translates retained notification text in the already open panel', () => {
    const segments = {
      titleSegments: [
        { key: 'notify.delivery.failed.title' },
        { key: 'notify.delivery.failed.titleSeparator' },
        { text: 'Build A' },
      ],
      bodySegments: [
        { key: 'notify.column.banner.label' },
        { key: 'notify.delivery.failed.body' },
        { key: 'notify.delivery.failed.causeSeparator' },
        { text: 'permission denied' },
      ],
    }
    const container = mount({
      occurrences: [occurrence({ title: 'raw title', body: 'raw body', ...segments })],
    })
    expect(container.textContent).toContain('Not delivered: Build A')
    expect(container.textContent).toContain('OS banner could not deliver it: permission denied')

    setActiveLocale('ru')

    expect(container.textContent).toContain('Не доставлено: Build A')
    expect(container.textContent).toContain(
      'Баннер ОС — не удалось доставить уведомление: permission denied',
    )
    expect(container.textContent).not.toContain('Not delivered: Build A')
  })

  it('keeps each raw slot readable when a segment field is absent or a key is unknown', () => {
    const segments = { bodySegments: [{ text: 'partial ' }, { key: 'unknown.segment' }] }
    const olderNotification = occurrence({
      title: 'Original title',
      body: 'Original body',
      ...segments,
    })
    Reflect.deleteProperty(olderNotification, 'titleSegments')
    setActiveLocale('ru')
    const container = mount({ occurrences: [olderNotification] })

    expect(container.textContent).toContain('Original title')
    expect(container.textContent).toContain('Original body')
    expect(container.textContent).not.toContain('unknown.segment')
    expect(container.textContent).not.toContain('partial')
  })

  it('retranslates each title in an expanded run without substituting the latest title', () => {
    const member = (id: string, title: string) => ({
      id,
      at: '2026-08-22T10:00:00Z',
      title: `Not delivered: ${title}`,
      titleSegments: [
        { key: 'notify.delivery.failed.title' },
        { key: 'notify.delivery.failed.titleSeparator' },
        { text: title },
      ],
      read: false,
    })
    const latest = member('m2', 'Build B')
    const oldest = member('m1', 'Build A')
    const container = mount({
      occurrences: [
        occurrence({
          count: 2,
          title: latest.title,
          titleSegments: latest.titleSegments,
          run: [latest, oldest],
        }),
      ],
    })
    fireEvent.click(container.querySelector('.ui-record-row__disclosure')!)
    const titles = () =>
      [...container.querySelectorAll('.notifications-panel__run .ui-record-row__title')].map(
        (title) => title.textContent,
      )
    expect(titles()).toEqual(['Not delivered: Build B', 'Not delivered: Build A'])

    setActiveLocale('ru')

    expect(titles()).toEqual(['Не доставлено: Build B', 'Не доставлено: Build A'])
  })

  it('agrees with the number of dropped notifications', () => {
    setActiveLocale('ru')
    const container = mount({
      dropped: { count: 1, oldest: '2026-08-22T09:00:00Z', newest: '2026-08-22T09:30:00Z' },
    })
    const dropped = container.querySelector('[data-testid="notifications-dropped"]')
    expect(dropped?.textContent).toContain('1 уведомление выброшено')
  })
})
