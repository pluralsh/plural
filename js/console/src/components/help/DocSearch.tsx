import { DocSearchModal } from '@docsearch/react'
import { useKeyDown } from '@react-hooks-library/core'
import { createPortal } from 'react-dom'
import insights from 'search-insights'

// algolia's client loads this from a public cdn if it isn't there yet
;(window as { aa?: unknown }).aa ??= insights

export function DocSearch({
  isOpen,
  onClose,
}: {
  isOpen: boolean
  onClose: any
}) {
  useKeyDown(['Escape'], (e) => {
    if (!isOpen) return

    e.stopPropagation()
    onClose()
  })

  if (!isOpen) {
    return null
  }

  return createPortal(
    <DocSearchModal
      appId="YTTFBOBVDJ"
      indexName="plural"
      apiKey="7a4dbe4b26eb19140c283ff40ff536b5"
      placeholder="Search Plural docs"
      onAskAiToggle={() => {}}
      navigator={{
        navigate: ({ itemUrl }) => {
          const windowReference = window.open(itemUrl, '_blank', 'noopener')

          if (windowReference) {
            windowReference.focus()
          }
        },
      }}
      getMissingResultsUrl={({ query }) =>
        `https://github.com/pluralsh/documentation/issues/new?title=${query}`
      }
      initialScrollY={window.scrollY}
      initialQuery=""
      onClose={() => {
        onClose()
      }}
    />,
    document.body
  )
}
