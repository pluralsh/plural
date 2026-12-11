import {
  Button,
  Callout,
  Chip,
  Flex,
  FormField,
  Input,
  Switch,
  ValidatedInput,
} from '@pluralsh/design-system'
import { useContext, useLayoutEffect, useMemo, useState } from 'react'
import { useTheme } from 'styled-components'

import CurrentUserContext from '../../contexts/CurrentUserContext'
import {
  Account,
  DomainMapping,
  DomainMappingInput,
  useConsumerEmailDomainsSuspenseQuery,
  useUpdateAccountMutation,
  useVerifyDomainMappingMutation,
} from '../../generated/graphql'
import { useUpdateState } from '../../hooks/useUpdateState'
import { notNil, notNilAnd } from '../../utils/ts-notNil'
import { GqlError } from '../utils/Alert'
import { Body2P } from '../utils/Typography'
import { DeleteIconButton } from '../utils/IconButtons'
import { List, ListItem } from '../utils/List'
import SaveButton from '../utils/SaveButton'
import { SubpageCard, SubpageHeader } from '../utils/layout/SubpageLayout'

import { FROM_EMAIL_CONFIRMATION_KEY } from 'components/users/EmailConfirmation'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { Confirm } from '../utils/Confirm'
import { InfoTooltip } from '../profile/InfoTooltip'

const ENFORCE_GOOGLE_TOOLTIP =
  'When enabled, any user in this account who does not log in through an SSO domain mapping must log in with Google. ' +
  'Users on other login methods are switched to Google on their next Google login. ' +
  'Enforcement requires a verified domain with SSO enabled and is paused if no such domain remains. ' +
  'Service accounts are unaffected.'

const ENFORCE_MFA_TOOLTIP =
  'When enabled, every user in this account must register an mfa device before using Plural, including users who log in with Google or SSO. ' +
  'Users without a device are sent through setup on their next request. Service accounts are unaffected.'

const ENFORCE_DOMAINS_TOOLTIP =
  'When enabled, only users whose email is on one of your verified domains can log in to this account. ' +
  'Anyone else in the account, including users who joined through invites, is locked out until this is disabled. ' +
  'Enforcement requires a verified domain with SSO enabled and is paused if no such domain remains. ' +
  'Service accounts are unaffected.'

type DomainMappingFuncProps = {
  mapping: DomainMapping
  remove: () => void
  first: boolean
  last: boolean
  canEdit: boolean
}

const toMappingInput = (
  mapping: Pick<DomainMapping, 'id' | 'domain' | 'enableSso'>
): DomainMappingInput => ({
  id: mapping.id,
  domain: mapping.domain,
  enableSso: mapping.enableSso,
})

function DomainMappingFunc({
  mapping,
  remove,
  first,
  last,
  canEdit,
}: DomainMappingFuncProps) {
  const theme = useTheme()
  const [confirm, setConfirm] = useState(false)
  const [verify, { data, loading, error }] = useVerifyDomainMappingMutation({
    variables: { id: mapping.id },
  })
  const verified = data?.verifyDomainMapping?.verified ?? mapping.verified

  return (
    <>
      <ListItem
        first={first}
        last={last}
      >
        <Flex
          gap="medium"
          alignItems="center"
        >
          <div css={{ width: '100%', flexGrow: 1 }}>
            <span css={{ fontWeight: 'bold' }}>{mapping.domain}</span>
            {!verified && mapping.verificationToken && (
              <Body2P
                $color="text-light"
                css={{ marginTop: theme.spacing.xxsmall }}
              >
                Users won&apos;t join automatically until you prove you own this
                domain. Add a TXT record at{' '}
                <code>{mapping.verificationRecord}</code> with the value{' '}
                <code>{mapping.verificationToken}</code>, then verify.
              </Body2P>
            )}
            {error && (
              <GqlError
                error={error}
                header="Could not verify domain"
              />
            )}
          </div>
          <Flex
            flexDirection="row"
            alignItems="center"
            gap="small"
          >
            {!verified && <Chip severity="warning">Unverified</Chip>}
            {!verified && canEdit && (
              <Button
                secondary
                small
                type="button"
                loading={loading}
                onClick={() => verify().catch(() => undefined)}
              >
                Verify
              </Button>
            )}
            {mapping.enableSso && (
              <Chip
                severity="neutral"
                css={{
                  backgroundColor: theme.colors['fill-three'],
                  borderColor: theme.colors['border-input'],
                }}
              >
                SSO
              </Chip>
            )}
            <DeleteIconButton
              onClick={() => {
                setConfirm(true)
              }}
            />
          </Flex>
        </Flex>
      </ListItem>
      <Confirm
        title="Confirm deletion"
        text="Are you sure you want to delete this domain? This action is irreversible."
        label="Delete"
        open={confirm}
        close={() => {
          setConfirm(false)
        }}
        submit={() => {
          setConfirm(false)
          remove()
        }}
        destructive
      />
    </>
  )
}

function toFormState(account: Pick<Account, 'name' | 'domainMappings'>) {
  return {
    name: `${account?.name || ''}`,
    domainMappings: account?.domainMappings || [],
  }
}

export function AccountAttributes() {
  const theme = useTheme()
  const user = useContext(CurrentUserContext)
  const canEdit = useCanEdit()
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { data: consumerEmailData } = useConsumerEmailDomainsSuspenseQuery()
  const [showDomainMappingCallout, setShowDomainMappingCallout] =
    useState(false)
  const curUserDomain = user.email.split('@')[1]

  const {
    state: formState,
    hasUpdates,
    update: updateFormState,
  } = useUpdateState(toFormState(user.account))

  const sortedDomainMappings = useMemo(
    () =>
      (formState.domainMappings || [])
        .filter(notNil)
        .sort((m1, m2) =>
          `${m1?.domain} || ''`
            .toLowerCase()
            .localeCompare(`${m2?.domain} || ''`.toLowerCase())
        ),
    [formState.domainMappings]
  )

  const [domain, setDomain] = useState(
    sortedDomainMappings?.some((m) => m?.domain === curUserDomain)
      ? ''
      : curUserDomain
  )

  // read from the apollo-backed current user rather than local form state, so verifying a domain
  // or toggling enforcement is reflected immediately
  const enforceDomainMappings = !!user.account?.enforceDomainMappings
  const enforceGoogleAuth = !!user.account?.enforceGoogleAuth
  const enforceMfa = !!user.account?.enforceMfa
  const canEnforceDomains = !!user.account?.domainMappings?.some(
    (mapping) => mapping?.verified && mapping?.enableSso
  )

  // separate from the main mutation so toggling never resets unsaved form edits
  const [enforceMutation, { loading: enforceLoading, error: enforceError }] =
    useUpdateAccountMutation()

  const [mutation, { loading, error }] = useUpdateAccountMutation({
    variables: {
      attributes: {
        name: formState.name,
        domainMappings: (formState.domainMappings || [])
          .filter(notNil)
          .map(toMappingInput),
      },
    },
    update: (_cache, { data }) => {
      if (data?.updateAccount) updateFormState(toFormState(data.updateAccount))
    },
  })

  const addDomain = (d: string) => {
    const newDomains = [
      { domain: d },
      ...(user.account?.domainMappings?.filter(notNil).map(toMappingInput) ||
        []),
    ]

    mutation({ variables: { attributes: { domainMappings: newDomains } } })
  }

  const rmDomain = (d?: string) => {
    const newDomains = (user.account?.domainMappings || [])
      .filter(notNilAnd((mapping) => mapping?.domain !== d))
      .map(toMappingInput)

    mutation({ variables: { attributes: { domainMappings: newDomains } } })
  }

  const setEnforceDomains = (enforce: boolean) =>
    enforceMutation({
      variables: { attributes: { enforceDomainMappings: enforce } },
    }).catch(() => undefined)

  const setEnforceGoogle = (enforce: boolean) =>
    enforceMutation({
      variables: { attributes: { enforceGoogleAuth: enforce } },
    }).catch(() => undefined)

  const setEnforceMfa = (enforce: boolean) =>
    enforceMutation({
      variables: { attributes: { enforceMfa: enforce } },
    }).catch(() => undefined)

  function handleAddDomain() {
    if (!domain) return
    addDomain(domain)
    setDomain('')
  }

  useLayoutEffect(() => {
    // only run this logic if we're coming from email confirmation
    if (!!user && searchParams.get(FROM_EMAIL_CONFIRMATION_KEY) === 'true') {
      const consumerDomains =
        consumerEmailData?.account?.consumerEmailDomains ?? []
      // if user is on a consumer domain, on an already-mapped domain, or is not an admin, they should just land on the home page
      if (
        consumerDomains.includes(curUserDomain) ||
        sortedDomainMappings.some(
          (mapping) => mapping?.domain === curUserDomain
        ) ||
        !canEdit
      ) {
        navigate('/')
      } else {
        setSearchParams({})
        setShowDomainMappingCallout(true)
      }
    }
  }, [
    user,
    searchParams,
    consumerEmailData,
    curUserDomain,
    sortedDomainMappings,
    domain,
    canEdit,
    navigate,
    setSearchParams,
    setShowDomainMappingCallout,
  ])

  return (
    <form
      onSubmit={(event) => {
        event.preventDefault()
        if (hasUpdates) {
          mutation()
        }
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
        {showDomainMappingCallout && (
          <Callout title="Configure email domains">
            We see you're using a work email. Please add a domain mapping to
            ensure all members of your organization can access your account.
          </Callout>
        )}
        <FormField
          label="Email domains"
          hint="Register email domains to automatically add users to your account"
        >
          <Flex gap="small">
            <div css={{ flexGrow: 1 }}>
              <Input
                value={domain}
                width="100%"
                placeholder="enter an email domain"
                onKeyDown={(event) => {
                  if (event.key === 'Enter') {
                    event.preventDefault()
                    handleAddDomain()
                  }
                }}
                onChange={({ target: { value } }) => setDomain(value)}
              />
            </div>
            <Button
              secondary
              type="button"
              disabled={!domain}
              onClick={() => {
                handleAddDomain()
              }}
            >
              Add
            </Button>
          </Flex>
        </FormField>
        {sortedDomainMappings.length > 0 && (
          <List hue="lighter">
            {sortedDomainMappings.map((mapping, i) => (
              <DomainMappingFunc
                key={mapping?.domain}
                mapping={mapping}
                first={i === 0}
                last={i === sortedDomainMappings.length - 1}
                canEdit={canEdit}
                remove={() => rmDomain(mapping?.domain)}
              />
            ))}
          </List>
        )}
        {(canEnforceDomains || enforceDomainMappings) && (
          <Flex
            alignItems="center"
            gap="xxsmall"
          >
            <Switch
              checked={enforceDomainMappings}
              disabled={!canEdit || enforceLoading}
              onChange={(checked) => setEnforceDomains(checked)}
            >
              Enforce domain mappings
            </Switch>
            <InfoTooltip label={ENFORCE_DOMAINS_TOOLTIP} />
          </Flex>
        )}
        {(canEnforceDomains || enforceGoogleAuth) && (
          <Flex
            alignItems="center"
            gap="xxsmall"
          >
            <Switch
              checked={enforceGoogleAuth}
              disabled={!canEdit || enforceLoading}
              onChange={(checked) => setEnforceGoogle(checked)}
            >
              Enforce Google auth
            </Switch>
            <InfoTooltip label={ENFORCE_GOOGLE_TOOLTIP} />
          </Flex>
        )}
        <Flex
          alignItems="center"
          gap="xxsmall"
        >
          <Switch
            checked={enforceMfa}
            disabled={!canEdit || enforceLoading}
            onChange={(checked) => setEnforceMfa(checked)}
          >
            Require multi-factor authentication
          </Switch>
          <InfoTooltip label={ENFORCE_MFA_TOOLTIP} />
        </Flex>
        {enforceError && (
          <GqlError
            error={enforceError}
            header="Could not update domain enforcement"
          />
        )}
      </SubpageCard>
    </form>
  )
}

function useCanEdit() {
  const user = useContext(CurrentUserContext)
  return !!user.roles?.admin || user.id === user.account?.rootUser?.id
}
