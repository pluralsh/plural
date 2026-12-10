import { useMutation, useQuery } from '@apollo/client'
import moment from 'moment'
import { useState } from 'react'
import lookup from 'country-code-lookup'
import {
  Button,
  Callout,
  Chip,
  Codeline,
  Flex,
  EmptyState,
  GraphIcon,
  IconFrame,
  ListBoxItem,
  ListIcon,
  Modal,
  Select,
} from '@pluralsh/design-system'

import { Placeholder } from '../utils/Placeholder'
import {
  appendConnection,
  deepUpdate,
  extendConnection,
  removeConnection,
  updateCache,
} from '../../utils/graphql'
import {
  CREATE_TOKEN,
  DELETE_TOKEN,
  TOKENS_Q,
  TOKEN_AUDITS,
  TOKEN_METRICS,
} from '../users/queries'
import { StandardScroller } from '../utils/SmoothScroller'
import { Table, TableData, TableRow } from '../utils/Table'
import { formatLocation } from '../../utils/geo'
import { Chloropleth } from '../utils/Chloropleth'
import { Confirm } from '../utils/Confirm'
import { DeleteIconButton } from '../utils/IconButtons'
import LoadingIndicator from '../utils/LoadingIndicator'
import { Body1P, Body2P, SpanSC } from '../utils/Typography'
import { SubpageHeader } from '../utils/layout/SubpageLayout'

import { InfoTooltip } from './InfoTooltip'
import { ListItem } from './ListItem'

const TOOLTIP =
  'Access tokens allow you to access the Plural API for automation and active Plural clusters. ' +
  'Tokens are hashed when stored, so their value is only shown once, right after they are created.'

const FULL_ACCESS = 'full'

// keep in sync with the access_token_scope_api enum in the graphql schema
const SCOPES = {
  [FULL_ACCESS]: {
    label: 'Full access',
    description: 'Can use every Plural API your user can.',
  },
  CLUSTER_PING: {
    label: 'cluster.ping',
    description:
      'Can only create and list cloud instances, read your account, and ping clusters. Used by Plural consoles.',
  },
}

const scopeLabel = (token) => {
  const apis = (token.scopes ?? []).map((scope) => scope?.api).filter(Boolean)

  return apis.length ? apis.join(', ') : SCOPES[FULL_ACCESS].label
}

function TokenAudits({ token }: any) {
  const [listRef, setListRef] = useState<any>(null)
  const { data, loading, fetchMore } = useQuery(TOKEN_AUDITS, {
    variables: { id: token.id },
    fetchPolicy: 'cache-and-network',
  })

  if (!data) return null

  const { pageInfo, edges } = data.token?.audits ?? {}

  if (!edges?.length) {
    return <>Token has yet to be used</>
  }

  return (
    <Flex
      direction="column"
      height="60vh"
      width="80vw"
    >
      <Table
        headers={['IP', 'Location', 'Timestamp', 'Count']}
        sizes={['25%', '25%', '25%', '25%']}
        width="100%"
        height="100%"
      >
        <Flex
          direction="column"
          width="100%"
          height="100%"
        >
          <StandardScroller
            listRef={listRef}
            setListRef={setListRef}
            hasNextPage={pageInfo.hasNextPage}
            items={edges}
            loading={loading}
            placeholder={Placeholder}
            mapper={({ node }, { next }) => (
              <TableRow
                key={node.id}
                last={!next.node}
              >
                <TableData>{node.ip}</TableData>
                <TableData>{formatLocation(node.country, node.city)}</TableData>
                <TableData>{moment(node.timestamp).format('lll')}</TableData>
                <TableData>{node.count}</TableData>
              </TableRow>
            )}
            loadNextPage={() =>
              pageInfo.hasNextPage &&
              fetchMore({
                variables: { cursor: pageInfo.endCursor },
                updateQuery: (prev, { fetchMoreResult: { token } }) =>
                  deepUpdate(prev, 'token', (prevToken) =>
                    extendConnection(prevToken, token.audits, 'audits')
                  ),
              })
            }
          />
        </Flex>
      </Table>
    </Flex>
  )
}

function TokenMetrics({ token }: any) {
  const { data } = useQuery(TOKEN_METRICS, {
    variables: { id: token.id },
    fetchPolicy: 'cache-and-network',
  })

  if (!data) return null

  const metrics = (data.token?.metrics ?? []).map(({ country, count }) => ({
    id: lookup.byIso(country)?.iso3,
    value: count,
  }))

  return (
    <Flex
      direction="column"
      gap="large"
      overflow="hidden"
    >
      <Body2P
        as="span"
        $color="text-xlight"
      >
        USAGE METRICS
      </Body2P>
      <div css={{ height: 400 }}>
        <Chloropleth data={metrics} />
      </div>
    </Flex>
  )
}

function AccessToken({ token, first, last }: any) {
  const [confirm, setConfirm] = useState(false)
  const [audits, setAudits] = useState(false)
  const [graph, setGraph] = useState(false)
  const [mutation, { loading, error }] = useMutation(DELETE_TOKEN, {
    variables: { id: token.id },
    update: (cache, { data: { deleteToken } }) =>
      // @ts-expect-error
      updateCache(cache, {
        query: TOKENS_Q,
        update: (prev) => removeConnection(prev, deleteToken, 'tokens'),
      }),
    onCompleted: () => setConfirm(false),
  })

  return (
    <>
      <ListItem
        first={first}
        last={last}
      >
        <Flex
          direction="column"
          width="100%"
          gap="xsmall"
        >
          <Flex
            gap="small"
            align="center"
          >
            <span css={{ fontWeight: 'bold' }}>plrl-{'•'.repeat(15)}</span>
            <Chip size="small">{scopeLabel(token)}</Chip>
          </Flex>
          <SpanSC $color="text-light">
            Created {moment(token.insertedAt).fromNow()}
          </SpanSC>
        </Flex>
        <Flex
          flex="0 0 auto"
          width="35%"
          align="center"
          direction="row"
          justify="end"
          gap="small"
        >
          <>
            <IconFrame
              textValue="Usage metrics"
              tooltip
              clickable
              size="small"
              icon={<GraphIcon />}
              onClick={() => setGraph(true)}
            />
            <Modal
              open={graph}
              size="custom"
              css={{ width: '900px' }}
              onClose={() => setGraph(false)}
            >
              <TokenMetrics token={token} />
            </Modal>
          </>
          <>
            <IconFrame
              textValue="Audit logs"
              tooltip
              clickable
              size="small"
              icon={<ListIcon />}
              onClick={() => setAudits(true)}
            />
            <Modal
              header="Audit logs"
              open={audits}
              onClose={() => setAudits(false)}
            >
              <TokenAudits token={token} />
            </Modal>
          </>
          <DeleteIconButton onClick={() => setConfirm(true)} />
        </Flex>
      </ListItem>
      <Confirm
        open={confirm}
        title="Delete Access Token"
        text="Are you sure you want to delete this api access token?"
        close={() => setConfirm(false)}
        submit={() => mutation()}
        loading={loading}
        destructive
        error={error}
      />
    </>
  )
}

function CreateTokenModal({
  open,
  onClose,
}: {
  open: boolean
  onClose: () => void
}) {
  const [scope, setScope] = useState<string>(FULL_ACCESS)
  const [created, setCreated] = useState<string | null>(null)
  const [mutation, { loading, error }] = useMutation(CREATE_TOKEN, {
    update: (cache, { data: { createToken } }) =>
      // @ts-expect-error
      updateCache(cache, {
        query: TOKENS_Q,
        update: (prev) => appendConnection(prev, createToken, 'tokens'),
      }),
    onCompleted: ({ createToken }) => setCreated(createToken?.token ?? null),
  })

  // a pending creation would otherwise land its token in a later, unrelated opening of the modal
  const close = () => {
    if (loading) return
    setCreated(null)
    setScope(FULL_ACCESS)
    onClose()
  }

  const create = () =>
    mutation({
      variables: {
        ...(scope === FULL_ACCESS ? {} : { scopes: [{ api: scope }] }),
      },
    }).catch(() => undefined)

  return (
    <Modal
      header={created ? 'Access token created' : 'Create access token'}
      open={open}
      onClose={close}
      actions={
        created ? (
          <Button onClick={close}>Done</Button>
        ) : (
          <Flex gap="small">
            <Button
              secondary
              onClick={close}
              disabled={loading}
            >
              Cancel
            </Button>
            <Button
              onClick={create}
              loading={loading}
            >
              Create
            </Button>
          </Flex>
        )
      }
    >
      {created ? (
        <Flex
          direction="column"
          gap="medium"
        >
          <Callout
            severity="warning"
            title="Copy your token now"
          >
            Tokens are hashed when stored, so this is the only time it will be
            shown. If you lose it, delete it and create a new one.
          </Callout>
          <Codeline>{created}</Codeline>
        </Flex>
      ) : (
        <Flex
          direction="column"
          gap="medium"
        >
          <Body1P>
            Choose what this token can access. The token's value is only shown
            once, right after it is created.
          </Body1P>
          <Select
            label="Scope"
            selectedKey={scope}
            onSelectionChange={(key) => setScope(key as string)}
          >
            {Object.entries(SCOPES).map(([key, { label, description }]) => (
              <ListBoxItem
                key={key}
                label={label}
                description={description}
              />
            ))}
          </Select>
          {error && (
            <Callout
              severity="danger"
              title="Could not create token"
            >
              {error.message}
            </Callout>
          )}
        </Flex>
      )}
    </Modal>
  )
}

export function AccessTokens() {
  const [creating, setCreating] = useState(false)
  const [listRef, setListRef] = useState<any>(null)
  const { data, loading: loadingTokens, fetchMore } = useQuery(TOKENS_Q)

  if (!data) return <LoadingIndicator />

  const { edges, pageInfo } = data.tokens ?? {}
  const createToken = () => setCreating(true)

  return (
    <Flex
      direction="column"
      shrink={0}
      height="100%"
      overflow="hidden"
    >
      <SubpageHeader
        title={
          <>
            Access tokens
            <InfoTooltip label={TOOLTIP} />
          </>
        }
      >
        <Button
          secondary
          onClick={createToken}
        >
          Create access token
        </Button>
      </SubpageHeader>
      <CreateTokenModal
        open={creating}
        onClose={() => setCreating(false)}
      />
      <Flex height="100%">
        {edges?.length ? (
          <StandardScroller
            listRef={listRef}
            setListRef={setListRef}
            items={edges}
            mapper={({ node }, { next, prev }) => (
              <AccessToken
                key={node.id}
                token={node}
                first={!prev.node}
                last={!next.node}
              />
            )}
            loading={loadingTokens}
            placeholder={Placeholder}
            hasNextPage={pageInfo?.hasNextPage}
            loadNextPage={() =>
              pageInfo?.hasNextPage &&
              fetchMore({
                variables: { cursor: pageInfo.endCursor },
                updateQuery: (prev, { fetchMoreResult: { tokens } }) =>
                  extendConnection(prev, tokens, 'tokens'),
              })
            }
          />
        ) : (
          <EmptyState message="Looks like you don't have any access tokens yet.">
            <Button onClick={createToken}>Create access token</Button>
          </EmptyState>
        )}
      </Flex>
    </Flex>
  )
}
