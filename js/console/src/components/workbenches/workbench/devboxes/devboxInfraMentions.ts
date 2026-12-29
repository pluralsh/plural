import {
  DEVBOX_SERVICE_TAG,
  DEVBOX_STACK_TAG,
} from 'components/ai/chatbot/devboxChips'
import { buildChipFromAttrs } from 'components/utils/contentEditableChips'
import {
  ServiceDeploymentsRowFragment,
  StackTinyFragment,
  WorkbenchFragment,
} from 'generated/graphql'
import { useOutletContext } from 'react-router-dom'
import type { WorkbenchOutletContext } from '../Workbench'

export const INFRA_MENTION_TRIGGER = '@>'

// which kinds `@>` offers: only those the devbox's MCP server can read, so a
// mentioned object always has a tool behind it (plrl_service, plrl_stack)
export type DevboxInfraScope = { services: boolean; stacks: boolean }

export function infraMentionScope(
  workbench: Nullable<Pick<WorkbenchFragment, 'configuration'>>
): Nullable<DevboxInfraScope> {
  const infra = workbench?.configuration?.infrastructure
  const scope = { services: !!infra?.services, stacks: !!infra?.stacks }
  return scope.services || scope.stacks ? scope : null
}

// the scope of the workbench page the devbox is open in; none outside one
export function useDevboxInfraMentions(): Nullable<DevboxInfraScope> {
  const context = useOutletContext<Nullable<Partial<WorkbenchOutletContext>>>()
  return infraMentionScope(context?.workbench)
}

export type DevboxInfraMentionQuery = {
  start: number
  end: number
  query: string
}

// an `@>name` token under the caret, starting the prompt or after whitespace
export function getInfraMentionQuery(
  text: string,
  caret: number = text.length
): Nullable<DevboxInfraMentionQuery> {
  const before = /(^|\s)@>(\S*)$/.exec(text.slice(0, caret))
  if (!before) return null
  const query = before[2]
  return {
    start: caret - query.length - INFRA_MENTION_TRIGGER.length,
    end: caret + (/^\S*/.exec(text.slice(caret))?.[0].length ?? 0),
    query,
  }
}

export type DevboxServiceMention = Pick<
  ServiceDeploymentsRowFragment,
  'id' | 'name' | 'namespace' | 'status' | 'git' | 'helm' | 'repository'
> & {
  cluster?: Nullable<{ id: string; name: string; handle?: Nullable<string> }>
}

export function serviceMentionAttrs(svc: DevboxServiceMention) {
  return {
    'service-id': svc.id,
    'item-name': svc.name,
    tool: 'plrl_service',
    cluster: svc.cluster?.handle || svc.cluster?.name,
    'cluster-id': svc.cluster?.id,
    namespace: svc.namespace,
    status: svc.status,
    repository: svc.repository?.url,
    'git-ref': svc.git?.ref,
    'git-folder': svc.git?.folder,
    'helm-chart': svc.helm?.chart,
    'helm-version': svc.helm?.version,
    'helm-url': svc.helm?.url,
  }
}

export type DevboxStackMention = Pick<
  StackTinyFragment,
  'name' | 'type' | 'status' | 'repository'
> & { id: string }

export function stackMentionAttrs(stack: DevboxStackMention) {
  return {
    'stack-id': stack.id,
    'item-name': stack.name,
    tool: 'plrl_stack',
    type: stack.type,
    status: stack.status,
    repository: stack.repository?.url,
  }
}

export const serviceMentionChip = (svc: DevboxServiceMention): HTMLElement =>
  buildChipFromAttrs(DEVBOX_SERVICE_TAG, serviceMentionAttrs(svc))

export const stackMentionChip = (stack: DevboxStackMention): HTMLElement =>
  buildChipFromAttrs(DEVBOX_STACK_TAG, stackMentionAttrs(stack))
