import { ValidatedInput } from '@pluralsh/design-system'
import { useContext } from 'react'
import { useTheme } from 'styled-components'

import CurrentUserContext from '../../contexts/CurrentUserContext'
import { Account, useUpdateAccountMutation } from '../../generated/graphql'
import { useUpdateState } from '../../hooks/useUpdateState'
import { GqlError } from '../utils/Alert'
import SaveButton from '../utils/SaveButton'
import { SubpageCard, SubpageHeader } from '../utils/layout/SubpageLayout'

function toFormState(account: Pick<Account, 'name'>) {
  return { name: `${account?.name || ''}` }
}

export function AccountAttributes() {
  const theme = useTheme()
  const user = useContext(CurrentUserContext)
  const {
    state: formState,
    hasUpdates,
    update: updateFormState,
  } = useUpdateState(toFormState(user.account))

  const [mutation, { loading, error }] = useUpdateAccountMutation({
    variables: { attributes: { name: formState.name } },
    update: (_cache, { data }) => {
      if (data?.updateAccount) updateFormState(toFormState(data.updateAccount))
    },
  })

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault()
        if (hasUpdates) mutation()
      }}
      css={{
        display: 'flex',
        flexDirection: 'column',
        paddingBottom: theme.spacing.large,
      }}
    >
      <SubpageHeader title="General">
        <SaveButton
          dirty={hasUpdates}
          loading={loading}
          error={!!error}
        />
      </SubpageHeader>
      <SubpageCard>
        {error && (
          <GqlError
            error={error}
            header="Something went wrong"
          />
        )}
        <ValidatedInput
          label="Organization name"
          value={formState.name}
          onChange={({ target: { value } }) => updateFormState({ name: value })}
        />
      </SubpageCard>
    </form>
  )
}
