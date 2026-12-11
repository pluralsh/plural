import { ReactNode } from 'react'
import { useTheme } from 'styled-components'

import { Body2BoldP, Body2P } from '../Typography'

// A titled group of settings within a SubpageCard.
export function SubpageSection({
  header,
  description,
  children,
}: {
  header: ReactNode
  description?: ReactNode
  children?: ReactNode
}) {
  const theme = useTheme()

  return (
    <div>
      <div css={{ marginBottom: theme.spacing.small }}>
        <Body2BoldP>{header}</Body2BoldP>
        {description && <Body2P $color="text-light">{description}</Body2P>}
      </div>
      {children}
    </div>
  )
}
