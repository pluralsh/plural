import {
  Button,
  Callout,
  Chip,
  Flex,
  FormField,
  Input,
  Switch,
} from '@pluralsh/design-system'
import { useContext, useLayoutEffect, useMemo, useState } from 'react'
import { useNavigate, useSearchParams } from 'react-router-dom'
import { useTheme } from 'styled-components'

import CurrentUserContext from '../../contexts/CurrentUserContext'
import {
  DomainMapping,
  DomainMappingInput,
  useConsumerEmailDomainsSuspenseQuery,
  useUpdateAccountMutation,
  useVerifyDomainMappingMutation,
} from '../../generated/graphql'
import { notNil, notNilAnd } from '../../utils/ts-notNil'
import { InfoTooltip } from '../profile/InfoTooltip'
import { GqlError } from '../utils/Alert'
import { Confirm } from '../utils/Confirm'
import { DeleteIconButton } from '../utils/IconButtons'
import { List, ListItem } from '../utils/List'
import { SubpageCard, SubpageHeader } from '../utils/layout/SubpageLayout'
import { SubpageSection } from '../utils/layout/SubpageSection'
import { Body2P } from '../utils/Typography'

import { FROM_EMAIL_CONFIRMATION_KEY } from 'components/users/EmailConfirmation'

const ENFORCE_GOOGLE_TOOLTIP =
  'When enabled, every user in this account must log in with Google, except users on a verified domain with SSO enabled, who log in through SSO. ' +
  'Users on other login methods are switched to Google on their next Google login. ' +
  'You must be logged in with Google or SSO to turn this on. Service accounts are unaffected.'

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

const ENFORCE_REQUIRES_SSO =
  'Requires a verified domain mapping with SSO enabled.'

export function LoginSecurity() {
  const theme = useTheme()
  const user = useContext(CurrentUserContext)
  const canEdit = !!user.roles?.admin || user.id === user.account?.rootUser?.id
  const navigate = useNavigate()
  const [searchParams, setSearchParams] = useSearchParams()
  const { data: consumerEmailData } = useConsumerEmailDomainsSuspenseQuery()
  const [showDomainMappingCallout, setShowDomainMappingCallout] =
    useState(false)
  const curUserDomain = user.email.split('@')[1]

  const domainMappings = useMemo(
    () =>
      (user.account?.domainMappings || [])
        .filter(notNil)
        .sort((m1, m2) =>
          m1.domain.toLowerCase().localeCompare(m2.domain.toLowerCase())
        ),
    [user.account?.domainMappings]
  )

  const [domain, setDomain] = useState(
    domainMappings.some((m) => m.domain === curUserDomain) ? '' : curUserDomain
  )

  // read from the apollo-backed current user so verifying a domain or toggling enforcement is reflected immediately
  const enforceDomainMappings = !!user.account?.enforceDomainMappings
  const enforceGoogleAuth = !!user.account?.enforceGoogleAuth
  const enforceMfa = !!user.account?.enforceMfa
  const canEnforceDomains = domainMappings.some(
    (mapping) => mapping.verified && mapping.enableSso
  )

  const [mutation, { loading, error }] = useUpdateAccountMutation()

  const setMappings = (mappings: DomainMappingInput[]) =>
    mutation({
      variables: { attributes: { domainMappings: mappings } },
    }).catch(() => undefined)

  const addDomain = (d: string) =>
    setMappings([{ domain: d }, ...domainMappings.map(toMappingInput)])

  const rmDomain = (d?: string) =>
    setMappings(
      domainMappings
        .filter(notNilAnd((mapping) => mapping?.domain !== d))
        .map(toMappingInput)
    )

  const enforce = (attributes: Record<string, boolean>) =>
    mutation({ variables: { attributes } }).catch(() => undefined)

  function handleAddDomain() {
    if (!domain) return
    addDomain(domain)
    setDomain('')
  }

  useLayoutEffect(() => {
    // only run this logic if we're coming from email confirmation
    if (searchParams.get(FROM_EMAIL_CONFIRMATION_KEY) === 'true') {
      const consumerDomains =
        consumerEmailData?.account?.consumerEmailDomains ?? []
      // if user is on a consumer domain, on an already-mapped domain, or is not an admin, they should just land on the home page
      if (
        consumerDomains.includes(curUserDomain) ||
        domainMappings.some((mapping) => mapping.domain === curUserDomain) ||
        !canEdit
      ) {
        navigate('/')
      } else {
        setSearchParams({})
        setShowDomainMappingCallout(true)
      }
    }
  }, [
    searchParams,
    consumerEmailData,
    curUserDomain,
    domainMappings,
    canEdit,
    navigate,
    setSearchParams,
  ])

  return (
    <Flex
      direction="column"
      paddingBottom={theme.spacing.large}
    >
      <SubpageHeader title="Login security" />
      <SubpageCard>
        {error && (
          <GqlError
            error={error}
            header="Could not update login security"
          />
        )}
        <SubpageSection
          header="Domain mappings"
          description="Register email domains to automatically add users to your account, and optionally log them in through SSO."
        >
          <Flex
            direction="column"
            gap="medium"
          >
            {showDomainMappingCallout && (
              <Callout title="Configure email domains">
                We see you're using a work email. Please add a domain mapping to
                ensure all members of your organization can access your account.
              </Callout>
            )}
            <FormField label="Email domains">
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
                  disabled={!domain || !canEdit}
                  loading={loading}
                  onClick={handleAddDomain}
                >
                  Add
                </Button>
              </Flex>
            </FormField>
            {domainMappings.length > 0 && (
              <List hue="lighter">
                {domainMappings.map((mapping, i) => (
                  <DomainMappingFunc
                    key={mapping.domain}
                    mapping={mapping}
                    first={i === 0}
                    last={i === domainMappings.length - 1}
                    canEdit={canEdit}
                    remove={() => rmDomain(mapping.domain)}
                  />
                ))}
              </List>
            )}
          </Flex>
        </SubpageSection>
        <SubpageSection
          header="Enforcement"
          description="Restrict how members of this organization can log in."
        >
          <Flex
            direction="column"
            gap="medium"
          >
            <EnforcementSwitch
              label="Enforce domain mappings"
              tooltip={ENFORCE_DOMAINS_TOOLTIP}
              checked={enforceDomainMappings}
              disabled={
                !canEdit ||
                loading ||
                !(canEnforceDomains || enforceDomainMappings)
              }
              hint={
                !canEnforceDomains && !enforceDomainMappings
                  ? ENFORCE_REQUIRES_SSO
                  : undefined
              }
              onChange={(checked) =>
                enforce({ enforceDomainMappings: checked })
              }
            />
            <EnforcementSwitch
              label="Enforce Google auth"
              tooltip={ENFORCE_GOOGLE_TOOLTIP}
              checked={enforceGoogleAuth}
              disabled={!canEdit || loading}
              onChange={(checked) => enforce({ enforceGoogleAuth: checked })}
            />
            <EnforcementSwitch
              label="Require multi-factor authentication"
              tooltip={ENFORCE_MFA_TOOLTIP}
              checked={enforceMfa}
              disabled={!canEdit || loading}
              onChange={(checked) => enforce({ enforceMfa: checked })}
            />
          </Flex>
        </SubpageSection>
      </SubpageCard>
    </Flex>
  )
}

function EnforcementSwitch({
  label,
  tooltip,
  hint,
  checked,
  disabled,
  onChange,
}: {
  label: string
  tooltip: string
  hint?: string
  checked: boolean
  disabled: boolean
  onChange: (checked: boolean) => void
}) {
  return (
    <Flex direction="column">
      <Flex
        alignItems="center"
        gap="xxsmall"
      >
        <Switch
          checked={checked}
          disabled={disabled}
          onChange={onChange}
        >
          {label}
        </Switch>
        <InfoTooltip label={tooltip} />
      </Flex>
      {hint && <Body2P $color="text-light">{hint}</Body2P>}
    </Flex>
  )
}
