// Devbox prompt chips: their tags and labels, shared by the composer (which
// builds and restores them) and the transcript (which renders them).

// <plrl-devbox-file path="/home/plural/repo/main.go"></plrl-devbox-file>; a trailing `/` marks a directory
export const DEVBOX_FILE_TAG = 'plrl-devbox-file'
export const DEVBOX_FILE_ATTRIBUTES = ['path']

// <plrl-devbox-plan path="/home/plural/.claude/plans/x.md" title="Token federation"></plrl-devbox-plan>
// a plan the agent wrote, which opens in the plans panel; `title` is optional
export const DEVBOX_PLAN_TAG = 'plrl-devbox-plan'
export const DEVBOX_PLAN_ATTRIBUTES = ['path', 'title']

// an element picked in the box's browser, which the agent can find again with
// its selector on the page at url
export const DEVBOX_ELEMENT_TAG = 'plrl-devbox-element'
export const DEVBOX_ELEMENT_ATTRIBUTES = [
  'url',
  'selector',
  'tag',
  'text',
  'html',
]

// a Plural service or stack mentioned with `@>`, carrying what the agent needs
// to place it and the devbox MCP tool (and its argument) that reads the rest:
// <plrl-devbox-service service-id="…" item-name="api" cluster="prod" namespace="api" tool="plrl_service"></plrl-devbox-service>
// <plrl-devbox-stack stack-id="…" item-name="vpc" type="TERRAFORM" tool="plrl_stack"></plrl-devbox-stack>
export const DEVBOX_SERVICE_TAG = 'plrl-devbox-service'
export const DEVBOX_SERVICE_ATTRIBUTES = [
  'service-id',
  'item-name',
  'tool',
  'cluster',
  'cluster-id',
  'namespace',
  'status',
  'repository',
  'git-ref',
  'git-folder',
  'helm-chart',
  'helm-version',
  'helm-url',
]

export const DEVBOX_STACK_TAG = 'plrl-devbox-stack'
export const DEVBOX_STACK_ATTRIBUTES = [
  'stack-id',
  'item-name',
  'tool',
  'type',
  'status',
  'repository',
]

export const DEVBOX_CHIP_TAGS = [
  DEVBOX_FILE_TAG,
  DEVBOX_ELEMENT_TAG,
  DEVBOX_PLAN_TAG,
  DEVBOX_SERVICE_TAG,
  DEVBOX_STACK_TAG,
]

const ELEMENT_TEXT_LABEL = 32

export function elementLabel(attrs: Record<string, Nullable<string>>) {
  const tag = attrs.tag || 'element'
  const text = attrs.text?.trim()
  if (!text) return `<${tag}>`
  const short =
    text.length > ELEMENT_TEXT_LABEL
      ? `${text.slice(0, ELEMENT_TEXT_LABEL - 1)}…`
      : text
  return `<${tag}> ${short}`
}

// a devbox chip's label and tooltip, or null for other tags and chips missing
// what identifies them
export function devboxChip(
  tag: string,
  attrs: Record<string, Nullable<string>>
): Nullable<{ label: string; title: string }> {
  if (tag === DEVBOX_FILE_TAG && attrs.path) {
    const name = attrs.path.replace(/\/$/, '').split('/').pop() || attrs.path
    return {
      label: attrs.path.endsWith('/') ? `${name}/` : name,
      title: attrs.path,
    }
  }
  if (tag === DEVBOX_PLAN_TAG && attrs.path) {
    const name = attrs.path.split('/').pop() || attrs.path
    return { label: attrs.title?.trim() || name, title: attrs.path }
  }
  if (tag === DEVBOX_SERVICE_TAG && attrs['service-id']) {
    const name = attrs['item-name'] || attrs['service-id']
    return {
      label: attrs.cluster ? `${name} (${attrs.cluster})` : name,
      title: [
        `Service ${name}`,
        attrs.cluster &&
          `on ${attrs.cluster}${attrs.namespace ? ` in ${attrs.namespace}` : ''}`,
      ]
        .filter(Boolean)
        .join(' '),
    }
  }
  if (tag === DEVBOX_STACK_TAG && attrs['stack-id']) {
    const name = attrs['item-name'] || attrs['stack-id']
    return {
      label: name,
      title: attrs.type ? `Stack ${name} (${attrs.type})` : `Stack ${name}`,
    }
  }
  if (tag === DEVBOX_ELEMENT_TAG && attrs.selector)
    return {
      label: elementLabel(attrs),
      title: attrs.url ? `${attrs.selector}\n${attrs.url}` : attrs.selector,
    }
  return null
}
