import {
  DEVBOX_ELEMENT_TAG,
  DEVBOX_FILE_TAG,
} from 'components/ai/chatbot/devboxChips'
import {
  buildChipFromAttrs,
  insertChipAtRange,
  serializeEditableDiv,
  serializeRange,
} from 'components/utils/contentEditableChips'
import Fuse from 'fuse.js'
import { useEffect, useState } from 'react'
import { DevboxFileEntry, isDirectory } from './devboxWorkspaceApi'
import type { VoxlPickedElement as DevboxPickedElement } from './voxlClient'

export type DevboxMentionQuery = {
  start: number
  end: number
  // the directory to list, relative to home unless absolute; '' for home
  dir: string
  leaf: string
}

// an `@path` token under the caret, starting the prompt or after whitespace
export function getMentionQuery(
  text: string,
  caret: number = text.length
): Nullable<DevboxMentionQuery> {
  const before = /(^|\s)@(\S*)$/.exec(text.slice(0, caret))
  // `@>` opens the services and stacks picker instead (see devboxInfraMentions)
  if (!before || before[2].startsWith('>')) return null
  const path = before[2]
  const start = caret - path.length - 1
  const end = caret + (/^\S*/.exec(text.slice(caret))?.[0].length ?? 0)
  const slash = path.lastIndexOf('/')
  return {
    start,
    end,
    dir: path.slice(0, slash + 1),
    leaf: path.slice(slash + 1),
  }
}

export function matchFiles(
  entries: DevboxFileEntry[],
  leaf: string
): DevboxFileEntry[] {
  const visible = leaf.startsWith('.')
    ? entries
    : entries.filter((e) => !e.name.startsWith('.'))
  if (!leaf)
    return visible.toSorted(
      (a, b) =>
        Number(isDirectory(b)) - Number(isDirectory(a)) ||
        a.name.localeCompare(b.name)
    )
  const q = leaf.toLowerCase()
  const prefix = visible.filter((e) => e.name.toLowerCase().startsWith(q))
  const rest = new Fuse(
    visible.filter((e) => !prefix.includes(e)),
    { keys: ['name'], threshold: 0.4, ignoreLocation: true }
  )
    .search(leaf)
    .map(({ item }) => item)
  return [
    ...prefix.toSorted(
      (a, b) => a.name.length - b.name.length || a.name.localeCompare(b.name)
    ),
    ...rest,
  ]
}

// the serialized prompt up to the caret, so offsets line up with `serializeEditableDiv`
export function caretOffset(container: HTMLElement): number {
  const sel = document.getSelection()
  const end = sel?.rangeCount ? sel.getRangeAt(0) : null
  if (!end || !container.contains(end.endContainer))
    return serializeEditableDiv(container).length
  const before = document.createRange()
  before.selectNodeContents(container)
  before.setEnd(end.endContainer, end.endOffset)
  return serializeRange(before).length
}

// replaces `before` characters before the caret and `after` after it (a typed
// token, never spanning a chip) with a chip or text, leaving the caret past it
export function replaceAtCaret(
  container: HTMLElement,
  before: number,
  after: number,
  replacement: HTMLElement | string
) {
  const sel = document.getSelection()
  const caret = sel?.rangeCount ? textCaret(sel.getRangeAt(0)) : null
  if (!sel || !caret) return
  const { node, offset } = caret
  const range = document.createRange()
  range.setStart(node, Math.max(0, offset - before))
  range.setEnd(node, Math.min(node.length, offset + after))
  if (typeof replacement === 'string') {
    range.deleteContents()
    const text = document.createTextNode(replacement)
    range.insertNode(text)
    range.setStart(text, text.length)
    range.collapse(true)
    sel.removeAllRanges()
    sel.addRange(range)
  } else insertChipAtRange(container, replacement, range)
  container.dispatchEvent(new InputEvent('input', { bubbles: true }))
}

// the box of the character `before` characters before the caret (a typed token's `@` or `/`); null where it can't
// be measured, e.g. in jsdom
export function charRectBeforeCaret(
  container: HTMLElement,
  before: number
): Nullable<DOMRect> {
  const sel = document.getSelection()
  const caret = sel?.rangeCount ? textCaret(sel.getRangeAt(0)) : null
  if (!caret || !container.contains(caret.node)) return null
  if (before < 1 || before > caret.offset) return null
  const range = document.createRange()
  range.setStart(caret.node, caret.offset - before)
  range.setEnd(caret.node, caret.offset - before + 1)
  return range.getBoundingClientRect?.() ?? null
}

// the caret as a text position; after an insertion it can sit between nodes
function textCaret(range: Range): Nullable<{ node: Text; offset: number }> {
  const { endContainer: node, endOffset: offset } = range
  if (node instanceof Text) return { node, offset }
  const prev = node.childNodes[offset - 1]
  return prev instanceof Text ? { node: prev, offset: prev.length } : null
}

// an inline chip serializing to a file tag with the absolute path, which agents
// resolve regardless of their working directory
export const fileMentionChip = (path: string): HTMLElement =>
  buildChipFromAttrs(DEVBOX_FILE_TAG, { path })

// an inline chip serializing to an element picked in the box's browser
export const elementMentionChip = (el: DevboxPickedElement): HTMLElement =>
  buildChipFromAttrs(DEVBOX_ELEMENT_TAG, {
    url: el.url,
    selector: el.selector,
    tag: el.tag,
    text: el.text,
    html: el.html,
  })

// a path as typed after the `@`: relative to the directory being completed
// when it's beneath it, else absolute
export const mentionPath = (
  query: DevboxMentionQuery,
  root: Nullable<string>,
  path: string
) =>
  root && path.startsWith(root)
    ? `${query.dir}${path.slice(root.length)}`
    : path

// a picked directory is browsed into as typed text, keeping the menu open on its contents
export const directoryToken = (
  query: DevboxMentionQuery,
  entry: DevboxFileEntry,
  root: Nullable<string>
) => {
  const path = `${entry.path.replace(/\/$/, '')}/`
  return { token: mentionPath(query, root, path), path }
}

// the absolute directory being completed, if known; home's is its entries' parent
export const mentionRoot = (
  dir: string,
  mentions: Record<string, string>,
  entries: DevboxFileEntry[]
): Nullable<string> =>
  dir ? resolveMentionDir(dir, mentions, entries) : parentOf(entries[0]?.path)

const parentOf = (path: Nullable<string>) =>
  path ? `${path.slice(0, path.lastIndexOf('/'))}/` : null

// the absolute path of the directory being browsed: as recorded when it was
// picked, else the parent of its entries, else the typed path when absolute
export function resolveMentionDir(
  dir: string,
  mentions: Record<string, string>,
  entries: DevboxFileEntry[]
): Nullable<string> {
  if (!dir) return null
  if (mentions[dir]) return mentions[dir]
  return parentOf(entries[0]?.path) ?? (dir.startsWith('/') ? dir : null)
}

type Listing = { entries: DevboxFileEntry[]; error?: boolean }

const directoryKey = (dir: string) => dir.replace(/\/$/, '') || '~'

// a failure only replaces a key's listing when there's none to keep showing
const settled = (
  cur: Record<string, Listing>,
  key: string,
  listing: Listing
): Record<string, Listing> => ({
  ...cur,
  [key]: listing.error && cur[key] && !cur[key].error ? cur[key] : listing,
})

// searches everything beneath the directory being completed, afresh each time
// a query comes up, keeping the last results up while the next ones load
export function useDevboxFileSearch(
  searchFiles: Nullable<
    (path: string, query: string) => Promise<DevboxFileEntry[]>
  >,
  dir: Nullable<string>,
  query: string
): { entries: DevboxFileEntry[]; loading: boolean; error: boolean } {
  const [results, setResults] = useState<Record<string, Listing>>({})
  const [last, setLast] = useState<Nullable<Listing & { path: string }>>(null)
  const path = dir == null || !query ? null : directoryKey(dir)
  const key = path && `${path}\n${query}`

  useEffect(() => {
    if (!searchFiles || !path || !key) return
    const settle = (listing: Listing) => {
      setResults((cur) => settled(cur, key, listing))
      if (!listing.error) setLast({ ...listing, path })
    }
    searchFiles(path, query).then(
      (entries) => settle({ entries }),
      () => settle({ entries: [], error: true })
    )
  }, [searchFiles, path, query, key])

  const listing = key
    ? (results[key] ?? (last?.path === path ? last : null))
    : null
  return {
    entries: listing?.entries ?? [],
    loading: !!key && !!searchFiles && !listing,
    error: !!listing?.error,
  }
}

// lists the directory being completed afresh each time it comes up, showing
// its last listing meanwhile
export function useDevboxDirectory(
  listFiles: Nullable<(path: string) => Promise<DevboxFileEntry[]>>,
  dir: Nullable<string>
): { entries: DevboxFileEntry[]; loading: boolean; error: boolean } {
  const [listings, setListings] = useState<Record<string, Listing>>({})
  const key = dir == null ? null : directoryKey(dir)

  useEffect(() => {
    if (!listFiles || !key) return
    listFiles(key).then(
      (entries) => setListings((cur) => settled(cur, key, { entries })),
      () =>
        setListings((cur) => settled(cur, key, { entries: [], error: true }))
    )
  }, [listFiles, key])

  const listing = key ? listings[key] : undefined
  return {
    entries: listing?.entries ?? [],
    loading: !!key && !!listFiles && !listing,
    error: !!listing?.error,
  }
}
