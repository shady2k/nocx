/**
 * CatalogSidebar — C4b collapsible left catalog for SSH hosts and Favorites
 * (nocx-zdme4.3).
 *
 * Lists saved SSH profiles and starred favorites WITHOUT duplicating open
 * terminal sessions (the top tab strip is the single owner of open sessions).
 * Participates in #body as a flex sibling before #center-workspace so it
 * never overlaps terminal output and never shifts the top tab strip.
 */

import { For, Show, createEffect, createMemo } from 'solid-js'
import { render } from 'solid-js/web'
import { Button } from './ui/button'
import { IconButton } from './ui/icon-button'
import { ResizeHandle } from './ui/resize-handle'
import { PlusIcon, ServerIcon, PinIcon } from './ui/icons'
import {
  CATALOG_WIDTH_MAX,
  CATALOG_WIDTH_MIN,
  CATALOG_WIDTH_STEP,
  type ShellLayoutController,
} from './shell-layout'
import type { SSHProfile } from './profiles'
import { t, tPlural } from './i18n/locale-model'

export interface CatalogSidebarProps {
  layout: ShellLayoutController
  profiles: () => readonly SSHProfile[]
  onOpenProfile: (profile: SSHProfile) => void
  onManageConnections: () => void
}

export function CatalogSidebar(props: CatalogSidebarProps) {
  const favoriteSet = createMemo(() => new Set(props.layout.favoriteIds()))
  const favorites = createMemo(() => props.profiles().filter((p) => favoriteSet().has(p.id)))
  const sshHosts = createMemo(() => props.profiles())

  let asideRef: HTMLElement | undefined
  createEffect(() => {
    const w = `${props.layout.catalogWidth()}px`
    asideRef?.style.setProperty('--catalog-width', w)
    asideRef?.parentElement?.style.setProperty('--catalog-width', w)
  })

  const hostCountLabel = () => {
    const n = props.profiles().length
    return tPlural('catalog.hostsCount', n, n === 1 ? '{count} host' : '{count} hosts')
  }

  return (
    <aside
      ref={(el) => {
        asideRef = el
      }}
      class="catalog-sidebar"
      classList={{ collapsed: !props.layout.catalogOpen() }}
      aria-label={t('catalog.aria', 'Connections catalog')}
      hidden={!props.layout.catalogOpen()}
    >
      <div class="catalog-sidebar__inner">
        <div class="catalog-sidebar__header">
          <h2 class="catalog-sidebar__title">{t('catalog.title', 'Catalog')}</h2>
          <span class="catalog-sidebar__count">{hostCountLabel()}</span>
        </div>

        <div class="catalog-sidebar__body">
          <section class="catalog-sidebar__section" aria-label={t('catalog.ssh', 'SSH')}>
            <div class="catalog-sidebar__section-header">
              <span class="catalog-sidebar__section-label">{t('catalog.ssh', 'SSH')}</span>
              <IconButton
                size="sm"
                ariaLabel={t('catalog.addConnection', 'Manage connections')}
                title={t('catalog.addConnection', 'Manage connections')}
                onClick={() => props.onManageConnections()}
              >
                <PlusIcon />
              </IconButton>
            </div>
            <Show
              when={sshHosts().length > 0}
              fallback={
                <p class="catalog-sidebar__empty">
                  {t('catalog.sshEmpty', 'No saved SSH hosts yet.')}
                </p>
              }
            >
              <div class="catalog-sidebar__list">
                <For each={sshHosts()}>
                  {(profile) => {
                    const isFav = () => favoriteSet().has(profile.id)
                    const label = () =>
                      profile.name || `${profile.options.user}@${profile.options.host}`
                    return (
                      <div class="catalog-sidebar__row">
                        <Button
                          variant="ghost"
                          size="md"
                          leadingIcon
                          onClick={() => props.onOpenProfile(profile)}
                          title={`${profile.options.user}@${profile.options.host}`}
                        >
                          <ServerIcon />
                          <span class="catalog-sidebar__item-label">{label()}</span>
                        </Button>
                        <div class="catalog-sidebar__pin" data-pinned={isFav()}>
                          <IconButton
                            size="sm"
                            selected={isFav()}
                            ariaLabel={
                              isFav()
                                ? t('catalog.unfavorite', 'Remove from favorites')
                                : t('catalog.favorite', 'Add to favorites')
                            }
                            title={
                              isFav()
                                ? t('catalog.unfavorite', 'Remove from favorites')
                                : t('catalog.favorite', 'Add to favorites')
                            }
                            onClick={() => props.layout.toggleFavorite(profile.id)}
                          >
                            <PinIcon />
                          </IconButton>
                        </div>
                      </div>
                    )
                  }}
                </For>
              </div>
            </Show>
          </section>

          <section
            class="catalog-sidebar__section"
            aria-label={t('catalog.favorites', 'Favorites')}
          >
            <div class="catalog-sidebar__section-header">
              <span class="catalog-sidebar__section-label">
                {t('catalog.favorites', 'Favorites')}
              </span>
              <IconButton
                size="sm"
                ariaLabel={t('catalog.addConnection', 'Manage connections')}
                title={t('catalog.addConnection', 'Manage connections')}
                onClick={() => props.onManageConnections()}
              >
                <PlusIcon />
              </IconButton>
            </div>
            <Show
              when={favorites().length > 0}
              fallback={
                <p class="catalog-sidebar__empty">
                  {t('catalog.favoritesEmpty', 'Pin an SSH host to keep it here.')}
                </p>
              }
            >
              <div class="catalog-sidebar__list">
                <For each={favorites()}>
                  {(profile) => {
                    const label = () =>
                      profile.name || `${profile.options.user}@${profile.options.host}`
                    return (
                      <div class="catalog-sidebar__row">
                        <Button
                          variant="ghost"
                          size="md"
                          leadingIcon
                          onClick={() => props.onOpenProfile(profile)}
                          title={`${profile.options.user}@${profile.options.host}`}
                        >
                          <PinIcon />
                          <span class="catalog-sidebar__item-label">{label()}</span>
                        </Button>
                      </div>
                    )
                  }}
                </For>
              </div>
            </Show>
          </section>
        </div>
      </div>

      <ResizeHandle
        ariaLabel={t('catalog.resize', 'Resize catalog')}
        pane="before"
        value={props.layout.catalogWidth()}
        min={CATALOG_WIDTH_MIN}
        max={CATALOG_WIDTH_MAX}
        step={CATALOG_WIDTH_STEP}
        onChange={(w) => props.layout.setCatalogWidth(w, { persist: false })}
        onCommit={(w) => props.layout.setCatalogWidth(w, { persist: true })}
      />
    </aside>
  )
}

export function mountCatalogSidebar(host: HTMLElement, props: CatalogSidebarProps): () => void {
  return render(() => <CatalogSidebar {...props} />, host)
}
