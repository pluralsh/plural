import {
  Button,
  Callout,
  Chip,
  Flex,
  FormField,
  GearTrainIcon,
  Input,
  KubernetesIcon,
  Modal,
  PeopleIcon,
  Stepper,
  StepperSteps,
  Switch,
} from '@pluralsh/design-system'
import { TagSelection } from 'components/cd/services/TagSelection'
import ClusterSelector from 'components/cd/utils/ClusterSelector'
import {
  credentialTagEntries,
  JIT_GROUP_PREFIX,
} from 'components/temporary-credentials/temporaryCredentialUtils'
import { GqlError } from 'components/utils/Alert'
import {
  bindingToBindingAttributes,
  FormBindings,
} from 'components/utils/bindings'
import LoadingIndicator from 'components/utils/LoadingIndicator'
import { ModalMountTransition } from 'components/utils/ModalMountTransition'
import {
  AllProjectsOption,
  ProjectSelect,
} from 'components/utils/ProjectSelector'
import { Body2BoldP, CaptionP } from 'components/utils/typography/Text'
import {
  PolicyBindingFragment,
  TemporaryCredentialWithBindingsFragment,
  useTemporaryCredentialQuery,
  useUpsertTemporaryCredentialMutation,
} from 'generated/graphql'
import { isEmpty } from 'lodash'
import { useState } from 'react'
import styled from 'styled-components'

type Props = {
  open: boolean
  onClose: () => void
  // edits this credential, or creates one when unset
  credentialId?: string
}

export function TemporaryCredentialModal(props: Props) {
  return (
    <ModalMountTransition open={props.open}>
      <TemporaryCredentialModalInner {...props} />
    </ModalMountTransition>
  )
}

function TemporaryCredentialModalInner({ open, onClose, credentialId }: Props) {
  const { data, loading, error } = useTemporaryCredentialQuery({
    variables: { id: credentialId },
    skip: !credentialId,
    fetchPolicy: 'network-only',
  })
  const credential = data?.temporaryCredential

  if (credentialId && !credential)
    return (
      <Modal
        open={open}
        onClose={onClose}
        header="Edit temporary credential"
      >
        {loading ? (
          <LoadingIndicator />
        ) : (
          <GqlError
            header="Cannot load this temporary credential"
            error={error ?? 'Not found'}
          />
        )}
      </Modal>
    )

  return (
    <TemporaryCredentialForm
      open={open}
      onClose={onClose}
      credential={credential}
    />
  )
}

// a valid group name suffix, see TemporaryCredential's changeset
const GROUP_SUFFIX_RE = /^[a-zA-Z0-9][a-zA-Z0-9._:-]*$/
// go style durations like 30m or 1h30m
const DURATION_RE = /^(\d+h)?(\d+m)?(\d+s)?$/

type ClusterOption = { id: string; name: string }

// the stepper sits in the modal header, whose overline style (uppercase, spaced) it'd otherwise inherit
const StepTitle = styled.div(({ theme }) => ({
  ...theme.partials.text.body2,
  marginRight: theme.spacing.small,
  textTransform: 'none',
  letterSpacing: 'normal',
  whiteSpace: 'nowrap',
}))

const stepBase = { circleSize: 32, iconSize: 16, vertical: true }

const STEPS: StepperSteps = [
  {
    key: 'settings',
    stepTitle: <StepTitle>Settings</StepTitle>,
    IconComponent: GearTrainIcon,
    ...stepBase,
  },
  {
    key: 'kubernetes',
    stepTitle: <StepTitle>Kubernetes</StepTitle>,
    IconComponent: KubernetesIcon,
    ...stepBase,
  },
  {
    key: 'access',
    stepTitle: <StepTitle>Access</StepTitle>,
    IconComponent: PeopleIcon,
    ...stepBase,
  },
]

const ModalHeaderSC = styled.div(({ theme }) => ({
  display: 'flex',
  flexDirection: 'column',
  gap: theme.spacing.large,
}))

function TemporaryCredentialForm({
  open,
  onClose,
  credential,
}: {
  open: boolean
  onClose: () => void
  credential?: Nullable<TemporaryCredentialWithBindingsFragment>
}) {
  const editing = !!credential
  const [step, setStep] = useState(0)
  const last = step === STEPS.length - 1
  const [name, setName] = useState(credential?.name ?? '')
  const [description, setDescription] = useState(credential?.description ?? '')
  const [groupSuffix, setGroupSuffix] = useState(
    credential?.groupName.replace(JIT_GROUP_PREFIX, '') ?? ''
  )
  // follow the name until the group is edited by hand
  const [groupTouched, setGroupTouched] = useState(editing)
  const [duration, setDuration] = useState(credential?.duration ?? '1h')
  const [approvalsRequired, setApprovalsRequired] = useState(
    String(credential?.approvalsRequired ?? 1)
  )
  const [allowAdminSelfApproval, setAllowAdminSelfApproval] = useState(
    !!credential?.allowAdminSelfApproval
  )
  const [sudoRequired, setSudoRequired] = useState(
    credential?.sudoRequired ?? true
  )
  const [projectId, setProjectId] = useState(credential?.projectId ?? '')
  const [tags, setTags] = useState<Record<string, string>>(() =>
    Object.fromEntries(
      credentialTagEntries(credential?.tags).map(({ name, value }) => [
        name,
        value,
      ])
    )
  )
  const [clusters, setClusters] = useState<ClusterOption[]>(
    (credential?.clusters ?? []).flatMap((tc) =>
      tc?.cluster ? [{ id: tc.cluster.id, name: tc.cluster.name }] : []
    )
  )
  const [requestBindings, setRequestBindings] = useState<
    PolicyBindingFragment[]
  >(
    (credential?.requestBindings ?? []).filter(
      Boolean
    ) as PolicyBindingFragment[]
  )
  const [approveBindings, setApproveBindings] = useState<
    PolicyBindingFragment[]
  >(
    (credential?.approveBindings ?? []).filter(
      Boolean
    ) as PolicyBindingFragment[]
  )

  const approvals = Number(approvalsRequired)
  const groupValid = GROUP_SUFFIX_RE.test(groupSuffix)
  const durationValid = !!duration && DURATION_RE.test(duration)
  const approvalsValid =
    Number.isInteger(approvals) && approvals >= 1 && approvals <= 10
  // only settings has required fields, kubernetes scope and access are optional
  const valid = !!name.trim() && groupValid && durationValid && approvalsValid

  const [mutation, { loading, error }] = useUpsertTemporaryCredentialMutation({
    refetchQueries: ['TemporaryCredentials'],
    awaitRefetchQueries: true,
    onCompleted: onClose,
  })

  const submit = () =>
    mutation({
      variables: {
        attributes: {
          name: name.trim(),
          description: description.trim() || null,
          groupName: `${JIT_GROUP_PREFIX}${groupSuffix}`,
          duration,
          approvalsRequired: approvals,
          allowAdminSelfApproval,
          sudoRequired,
          projectId: projectId || null,
          tags: isEmpty(tags) ? null : JSON.stringify(tags),
          clusters: clusters.map(({ id }) => ({ clusterId: id })),
          requestBindings: requestBindings.map(bindingToBindingAttributes),
          approveBindings: approveBindings.map(bindingToBindingAttributes),
        },
      },
    }).catch(() => {})

  return (
    <Modal
      open={open}
      onClose={onClose}
      size="large"
      header={
        <ModalHeaderSC>
          {editing
            ? `Edit temporary credential · ${credential.name}`
            : 'Create temporary credential'}
          <Stepper
            stepIndex={step}
            steps={STEPS}
          />
        </ModalHeaderSC>
      }
      actions={
        <Flex gap="medium">
          <Button
            secondary
            onClick={step === 0 ? onClose : () => setStep(step - 1)}
          >
            {step === 0 ? 'Cancel' : 'Back'}
          </Button>
          {last && (
            <Button
              disabled={!valid}
              loading={loading}
              onClick={submit}
            >
              {editing ? 'Save' : 'Create'}
            </Button>
          )}
          {!last && (
            <Button
              disabled={step === 0 && !valid}
              onClick={() => setStep(step + 1)}
            >
              Next
            </Button>
          )}
        </Flex>
      }
    >
      <Flex
        direction="column"
        gap="large"
      >
        {error && (
          <GqlError
            header="Cannot save this temporary credential"
            error={error}
          />
        )}
        {step === 0 && editing && (
          <Callout
            severity="info"
            title="Saving cancels open requests"
          >
            Requests of this credential that are still waiting for approval, or
            approved but not yet activated, are cancelled when you save.
          </Callout>
        )}
        {step === 0 && (
          <>
            <FormField
              label="Name"
              required
              hint={editing ? "A credential's name can't change" : undefined}
            >
              <Input
                value={name}
                disabled={editing}
                onChange={(e) => {
                  setName(e.target.value)
                  if (!groupTouched)
                    setGroupSuffix(
                      e.target.value.trim().replace(/[^a-zA-Z0-9._:-]+/g, '-')
                    )
                }}
              />
            </FormField>
            <FormField label="Description">
              <Input
                value={description}
                onChange={(e) => setDescription(e.target.value)}
              />
            </FormField>
            <FormField
              label="Group"
              required
              error={!!groupSuffix && !groupValid}
              hint={
                <>
                  Bind it in console permissions (projects, clusters, stacks…)
                  and in your clusters' Kubernetes RBAC. It never has members,
                  so those bindings stay inert until a request is activated.
                  {!!groupSuffix &&
                    !groupValid &&
                    ' Use letters, numbers, ".", "_", ":" or "-", starting with a letter or number.'}
                </>
              }
            >
              <Input
                prefix={JIT_GROUP_PREFIX}
                value={groupSuffix}
                onChange={(e) => {
                  setGroupTouched(true)
                  setGroupSuffix(e.target.value.replace(JIT_GROUP_PREFIX, ''))
                }}
              />
            </FormField>
            <Flex gap="medium">
              <FormField
                label="Duration"
                required
                css={{ flex: 1 }}
                error={!durationValid}
                hint="How long an activated request lasts, e.g. 30m or 1h. The console caps it (1h by default)."
              >
                <Input
                  value={duration}
                  onChange={(e) => setDuration(e.target.value.trim())}
                />
              </FormField>
              <FormField
                label="Approvals required"
                required
                css={{ flex: 1 }}
                error={!approvalsValid}
                hint="Distinct approvers who must approve a request, 1 to 10."
              >
                <Input
                  type="number"
                  value={approvalsRequired}
                  onChange={(e) => setApprovalsRequired(e.target.value)}
                />
              </FormField>
            </Flex>
            <Flex
              direction="column"
              gap="xsmall"
            >
              <Switch
                checked={allowAdminSelfApproval}
                onChange={setAllowAdminSelfApproval}
              >
                Allow admins to approve their own requests
              </Switch>
              {allowAdminSelfApproval && (
                <Callout
                  severity="warning"
                  title="Admins can grant themselves this access"
                >
                  An admin who is also an approver could request and approve
                  this credential alone, without anyone else signing off. Leave
                  this off unless that's intended.
                </Callout>
              )}
            </Flex>
            <Flex
              direction="column"
              gap="xsmall"
            >
              <Switch
                checked={sudoRequired}
                onChange={setSudoRequired}
              >
                Require logging in again to activate
              </Switch>
              {!sudoRequired && (
                <Callout
                  severity="warning"
                  title="Any session or access token can activate this"
                >
                  Once a request is approved, whoever holds the requester's
                  session or access token can activate it. Service accounts can
                  use it too, so a CI job can request cluster access. Approvers
                  still have to log in again to approve.
                </Callout>
              )}
            </Flex>
          </>
        )}
        {step === 1 && (
          <Flex
            direction="column"
            gap="medium"
          >
            <Flex
              direction="column"
              gap="xxsmall"
            >
              <CaptionP $color="text-light">
                Limits which clusters a request can also get Kubernetes access
                on: a cluster qualifies only if it's in the project, has all of
                the tags, and is one of the listed clusters. Leave them all
                empty for console access only.
              </CaptionP>
            </Flex>
            <FormField
              label="Project"
              hint="Only clusters in this project. Leave on all projects to not filter by project."
            >
              <ProjectSelect
                allowSelectAll
                titleContent={null}
                selectedProject={projectId || AllProjectsOption.id}
                setSelectedProject={(id) =>
                  setProjectId(id === AllProjectsOption.id ? '' : id)
                }
              />
            </FormField>
            <FormField
              label="Cluster tags"
              hint="Only clusters that have all of these tags."
            >
              <TagSelection
                tags={tags}
                setTags={setTags}
              />
            </FormField>
            <ClusterField
              clusters={clusters}
              setClusters={setClusters}
            />
          </Flex>
        )}
        {step === 2 && (
          <>
            <Flex
              direction="column"
              gap="small"
            >
              <Body2BoldP>Who can request it</Body2BoldP>
              <FormBindings
                bindings={requestBindings}
                setBindings={setRequestBindings}
                hints={{
                  user: 'Users who can request this credential',
                  group: 'Groups whose members can request this credential',
                }}
              />
            </Flex>
            <Flex
              direction="column"
              gap="small"
            >
              <Body2BoldP>Who can approve requests</Body2BoldP>
              <FormBindings
                bindings={approveBindings}
                setBindings={setApproveBindings}
                hints={{
                  user: 'Users who can approve requests of this credential',
                  group: 'Groups whose members can approve requests',
                }}
              />
            </Flex>
          </>
        )}
      </Flex>
    </Modal>
  )
}

function ClusterField({
  clusters,
  setClusters,
}: {
  clusters: ClusterOption[]
  setClusters: (clusters: ClusterOption[]) => void
}) {
  return (
    <FormField
      label="Clusters"
      hint="Only these clusters, within the project and tags if set."
    >
      <Flex
        direction="column"
        gap="small"
      >
        <ClusterSelector
          clusterId={null}
          allowDeselect={false}
          placeholder="Add a cluster"
          onClusterChange={(cluster) => {
            if (!cluster || clusters.some(({ id }) => id === cluster.id)) return
            setClusters([...clusters, { id: cluster.id, name: cluster.name }])
          }}
        />
        {clusters.length === 0 ? (
          <CaptionP $color="text-xlight">No clusters yet</CaptionP>
        ) : (
          <Flex
            gap="xsmall"
            wrap="wrap"
          >
            {clusters.map((cluster) => (
              <Chip
                key={cluster.id}
                size="small"
                closeButton
                clickable
                onClick={() =>
                  setClusters(clusters.filter(({ id }) => id !== cluster.id))
                }
              >
                {cluster.name}
              </Chip>
            ))}
          </Flex>
        )}
      </Flex>
    </FormField>
  )
}
