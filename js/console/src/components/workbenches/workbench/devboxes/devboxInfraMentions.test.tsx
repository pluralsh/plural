import { styledThemeDark } from '@pluralsh/design-system'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  within,
} from '@testing-library/react'
import { serializeEditableDiv } from 'components/utils/contentEditableChips'
import {
  ServiceDeploymentStatus,
  StackStatus,
  StackType,
} from 'generated/graphql'
import { ThemeProvider } from 'styled-components'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { DevboxComposer } from './DevboxComposer'
import { getMentionQuery } from './devboxFileMentions'
import {
  getInfraMentionQuery,
  infraMentionScope,
  serviceMentionAttrs,
} from './devboxInfraMentions'

const service = {
  id: 'svc-1',
  name: 'api',
  namespace: 'api-ns',
  status: ServiceDeploymentStatus.Healthy,
  git: { ref: 'main', folder: 'charts/api' },
  helm: null,
  repository: { id: 'repo-1', url: 'https://github.com/acme/infra.git' },
  cluster: { id: 'clu-1', name: 'Prod', handle: 'prod' },
}

const stack = {
  id: 'stk-1',
  name: 'vpc',
  type: StackType.Terraform,
  status: StackStatus.Successful,
  repository: { url: 'https://github.com/acme/tf.git' },
}

const nodes = vi.hoisted(() => vi.fn())
vi.mock(
  'components/ai/chatbot/input/autocomplete/useInfraMentionNodes',
  () => ({ useInfraMentionNodes: nodes })
)

afterEach(() => {
  cleanup()
  nodes.mockReset()
})

describe('getInfraMentionQuery', () => {
  it('finds an @> token under the caret', () => {
    expect(getInfraMentionQuery('look at @>ap')).toEqual({
      start: 8,
      end: 12,
      query: 'ap',
    })
    expect(getInfraMentionQuery('@>')).toEqual({ start: 0, end: 2, query: '' })
    expect(getInfraMentionQuery('look at @>api now', 12)).toEqual({
      start: 8,
      end: 13,
      query: 'ap',
    })
  })

  it('ignores @> inside a word and plain file mentions', () => {
    expect(getInfraMentionQuery('a@>b')).toBeNull()
    expect(getInfraMentionQuery('look at @src')).toBeNull()
  })

  it('keeps file mentions from claiming an @> token', () => {
    expect(getMentionQuery('look at @>api')).toBeNull()
    expect(getMentionQuery('look at @src/')).not.toBeNull()
  })
})

describe('infraMentionScope', () => {
  it('offers only what the workbench exposes to its MCP server', () => {
    const bench = (infrastructure) => ({ configuration: { infrastructure } })
    expect(infraMentionScope(bench({ services: true }))).toEqual({
      services: true,
      stacks: false,
    })
    expect(infraMentionScope(bench({ kubernetes: true }))).toBeNull()
    expect(infraMentionScope(null)).toBeNull()
  })
})

describe('serviceMentionAttrs', () => {
  it('carries what places the service and the tool that reads it', () => {
    expect(serviceMentionAttrs(service)).toMatchObject({
      'service-id': 'svc-1',
      'item-name': 'api',
      tool: 'plrl_service',
      cluster: 'prod',
      'cluster-id': 'clu-1',
      namespace: 'api-ns',
      repository: 'https://github.com/acme/infra.git',
      'git-ref': 'main',
      'git-folder': 'charts/api',
    })
  })
})

describe('DevboxComposer @> mentions', () => {
  const renderComposer = (
    props: Partial<Parameters<typeof DevboxComposer>[0]> = {}
  ) => {
    const onSubmit = vi.fn()
    render(
      <ThemeProvider theme={styledThemeDark}>
        <DevboxComposer
          commands={[]}
          onSubmit={onSubmit}
          {...props}
        />
      </ThemeProvider>
    )
    return { onSubmit, prompt: screen.getByLabelText('Prompt') }
  }

  const type = (el: HTMLElement, value: string) => {
    el.textContent = value
    const range = document.createRange()
    range.setStart(el.firstChild!, value.length)
    range.collapse(true)
    document.getSelection()?.removeAllRanges()
    document.getSelection()?.addRange(range)
    fireEvent.input(el)
  }

  it('lists services and stacks and inserts a self-describing tag', () => {
    nodes.mockReturnValue({
      services: [service],
      stacks: [stack],
      servicesLoading: false,
      stacksLoading: false,
    })
    const { prompt, onSubmit } = renderComposer({
      infraMentions: { services: true, stacks: true },
    })
    type(prompt, 'why is @>a')

    const menu = screen.getByRole('listbox', { name: 'Services and stacks' })
    expect(
      within(menu)
        .getAllByRole('option')
        .map((o) => o.textContent)
    ).toEqual(['apiprod / api-ns', 'vpcterraform'])
    expect(nodes).toHaveBeenLastCalledWith({
      query: 'a',
      services: true,
      stacks: true,
    })

    fireEvent.keyDown(prompt, { key: 'Enter' })
    expect(prompt.querySelector('[data-chip]')?.textContent).toBe('api (prod)')
    expect(screen.queryByRole('listbox')).toBeNull()

    fireEvent.keyDown(prompt, { key: 'Enter' })
    const sent = onSubmit.mock.calls[0][0]
    expect(sent).toMatch(/^why is <plrl-devbox-service /)
    expect(sent).toContain('service-id="svc-1"')
    expect(sent).toContain('tool="plrl_service"')
    expect(sent).toContain('cluster="prod"')
    expect(sent).toContain('git-folder="charts/api"')
  })

  it('inserts a stack', () => {
    nodes.mockReturnValue({
      services: [],
      stacks: [stack],
      servicesLoading: false,
      stacksLoading: false,
    })
    const { prompt } = renderComposer({
      infraMentions: { services: false, stacks: true },
    })
    type(prompt, '@>vp')
    fireEvent.keyDown(prompt, { key: 'Tab' })
    expect(serializeEditableDiv(prompt)).toBe(
      '<plrl-devbox-stack stack-id="stk-1" item-name="vpc" tool="plrl_stack" type="TERRAFORM" status="SUCCESSFUL" repository="https://github.com/acme/tf.git"></plrl-devbox-stack> '
    )
  })

  it('stays a file mention without an infra scope', () => {
    const { prompt } = renderComposer()
    type(prompt, 'look at @>api')
    expect(screen.queryByRole('listbox')).toBeNull()
    expect(nodes).not.toHaveBeenCalled()
  })
})
