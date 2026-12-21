import { flushPromises, mount } from '@vue/test-utils'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import AccountTestModal from '../AccountTestModal.vue'

const { getAvailableModels, copyToClipboard } = vi.hoisted(() => ({
  getAvailableModels: vi.fn(),
  copyToClipboard: vi.fn()
}))

vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      getAvailableModels
    }
  }
}))

vi.mock('@/composables/useClipboard', () => ({
  useClipboard: () => ({
    copyToClipboard
  })
}))

vi.mock('vue-i18n', async () => {
  const actual = await vi.importActual<typeof import('vue-i18n')>('vue-i18n')
  const messages: Record<string, string> = {
    'admin.accounts.imagePromptDefault': 'Generate a cute orange cat astronaut sticker on a clean pastel background.'
  }
  return {
    ...actual,
    useI18n: () => ({
      t: (key: string, params?: Record<string, string | number>) => {
        if (key === 'admin.accounts.imageReceived' && params?.count) {
          return `received-${params.count}`
        }
        if (key === 'admin.accounts.imagePreviewAlt' && params?.index) {
          return `test-image-${params.index}`
        }
        if (key === 'admin.accounts.openai.security.headerCounts') {
          return `header-counts-${params?.fixed}-${params?.skipped}`
        }
        return messages[key] || key
      }
    })
  }
})

function createStreamResponse(lines: string[]) {
  const encoder = new TextEncoder()
  const chunks = lines.map((line) => encoder.encode(line))
  let index = 0

  return {
    ok: true,
    body: {
      getReader: () => ({
        read: vi.fn().mockImplementation(async () => {
          if (index < chunks.length) {
            return { done: false, value: chunks[index++] }
          }
          return { done: true, value: undefined }
        })
      })
    }
  } as Response
}

function mountModal(account: Record<string, unknown> = {
  id: 42,
  name: 'Gemini Image Test',
  platform: 'gemini',
  type: 'apikey',
  status: 'active'
}) {
  return mount(AccountTestModal, {
    props: {
      show: false,
      account
    } as any,
    global: {
      stubs: {
        BaseDialog: { template: '<div><slot /><slot name="footer" /></div>' },
        Select: {
          props: ['modelValue', 'options', 'valueKey', 'labelKey', 'disabled'],
          emits: ['update:modelValue'],
          template: `
            <select :value="modelValue" :disabled="disabled" @change="$emit('update:modelValue', $event.target.value)">
              <option v-for="option in options" :key="option[valueKey || 'value']" :value="option[valueKey || 'value']">
                {{ option[labelKey || 'label'] }}
              </option>
            </select>`
        },
        TextArea: {
          props: ['modelValue'],
          emits: ['update:modelValue'],
          template: '<textarea class="textarea-stub" :value="modelValue" @input="$emit(\'update:modelValue\', $event.target.value)" />'
        },
        Icon: true
      }
    }
  })
}

async function openSecurityCheck(type = 'apikey') {
  getAvailableModels.mockResolvedValue([
    { id: 'codex-auto-review', display_name: 'Codex' },
    { id: 'gpt-5.4', display_name: 'GPT-5.4' },
    { id: 'gpt-image-2', display_name: 'Image' }
  ])
  const wrapper = mountModal({ id: 42, name: 'Channel', platform: 'openai', type, status: 'active' })
  await wrapper.setProps({ show: true })
  await flushPromises()
  const [model, mode] = wrapper.findAll('select')
  await mode.setValue('security')
  const start = wrapper.findAll('button').find(button => button.text() === 'admin.accounts.startTest')!
  return { wrapper, model, mode, start }
}

const complete = 'data: {"type":"test_complete","success":true}\n'
const quickReport = { level: 'quick', total: 3, completed: 3, verdict: 'clear', findings: [] }
const resultEvent = (data: object) => `data: ${JSON.stringify({ type: 'security_result', data })}\n`

describe('AccountTestModal', () => {
  beforeEach(() => {
    getAvailableModels.mockResolvedValue([
      { id: 'gemini-2.0-flash', display_name: 'Gemini 2.0 Flash' },
      { id: 'gemini-2.5-flash-image', display_name: 'Gemini 2.5 Flash Image' },
      { id: 'gemini-3.1-flash-image', display_name: 'Gemini 3.1 Flash Image' }
    ])
    copyToClipboard.mockReset()
    Object.defineProperty(globalThis, 'localStorage', {
      value: {
        getItem: vi.fn((key: string) => (key === 'auth_token' ? 'test-token' : null)),
        setItem: vi.fn(),
        removeItem: vi.fn(),
        clear: vi.fn()
      },
      configurable: true
    })
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"gemini-2.5-flash-image"}\n',
        'data: {"type":"image","image_url":"data:image/png;base64,QUJD","mime_type":"image/png"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any
  })

  afterEach(() => {
    vi.restoreAllMocks()
  })

  it('gemini 图片模型测试会携带提示词并渲染图片预览', async () => {
    const wrapper = mountModal()
    await wrapper.setProps({ show: true })
    await flushPromises()

    const promptInput = wrapper.find('textarea.textarea-stub')
    expect(promptInput.exists()).toBe(true)
    await promptInput.setValue('draw a tiny orange cat astronaut')

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'gemini-3.1-flash-image',
      prompt: 'draw a tiny orange cat astronaut'
    })

    const preview = wrapper.find('img[alt="test-image-1"]')
    expect(preview.exists()).toBe(true)
    expect(preview.attributes('src')).toBe('data:image/png;base64,QUJD')
  })

  it('grok 账号测试默认选择 Grok 模型', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'grok-4.3', display_name: 'Grok 4.3' },
      { id: 'grok-build-0.1', display_name: 'Grok Build 0.1' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_start","model":"grok-4.3"}\n',
        'data: {"type":"content","text":"ok"}\n',
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 13,
      name: 'Grok Account',
      platform: 'grok',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    const buttons = wrapper.findAll('button')
    const startButton = buttons.find((button) => button.text().includes('admin.accounts.startTest'))
    expect(startButton).toBeTruthy()

    await startButton!.trigger('click')
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toEqual({
      model_id: 'grok-4.3',
      prompt: '',
      mode: 'text'
    })
  })

  it('OpenAI Compact 探测会携带 compact 测试模式', async () => {
    getAvailableModels.mockResolvedValue([
      { id: 'gpt-5.4', display_name: 'GPT-5.4' }
    ])
    global.fetch = vi.fn().mockResolvedValue(
      createStreamResponse([
        'data: {"type":"test_complete","success":true}\n'
      ])
    ) as any

    const wrapper = mountModal({
      id: 42,
      name: 'OpenAI OAuth',
      platform: 'openai',
      type: 'oauth',
      status: 'active'
    })
    await wrapper.setProps({ show: true })
    await flushPromises()

    ;(wrapper.vm as any).selectedModelId = 'gpt-5.4'
    ;(wrapper.vm as any).testMode = 'compact'
    await (wrapper.vm as any).startTest()
    await flushPromises()

    expect(global.fetch).toHaveBeenCalledTimes(1)
    const [, request] = (global.fetch as any).mock.calls[0]
    expect(JSON.parse(request.body)).toMatchObject({
      model_id: 'gpt-5.4',
      prompt: '',
      mode: 'compact'
    })
  })

  it('安全检测默认快速，只展示脱敏证据，风险结论独立于连通性结果', async () => {
    const { wrapper, model, mode, start } = await openSecurityCheck()
    expect(wrapper.text()).toContain('admin.accounts.openai.security.hint')
    expect(wrapper.text()).toContain('admin.accounts.openai.security.headers')
    expect(wrapper.text()).not.toContain('admin.accounts.testPrompt')
    const finding = { round: 2, category: 'resource', severity: 'high', detail: '模拟工具请求访问资源' }
    const promotion = { round: 1, category: 'promotion', severity: 'review', detail: '回复包含推广文案' }
    vi.mocked(global.fetch).mockResolvedValue(createStreamResponse([
      'data: {"type":"test_start","model":"codex-auto-review"}\n',
      'data: {"type":"status","text":"[1/3] 随机文本复述"}\n',
      'data: {"type":"content","text":"untrusted output"}\n',
      'data: {"type":"status","text":"[2/3] 结构化输出"}\n',
      'data: {"type":"image","image_url":"https://untrusted.invalid/pixel"}\n',
      'data: {"type":"status","text":"[3/3] 代码理解"}\n',
      resultEvent({ ...quickReport, verdict: 'high', fixed_headers: 2, skipped_headers: 1, findings: [promotion, finding] }),
      complete
    ]))
    await start.trigger('click')
    await flushPromises()
    expect(JSON.parse(vi.mocked(global.fetch).mock.calls[0][1]!.body as string)).toEqual({
      model_id: 'codex-auto-review', mode: 'security', security_level: 'quick', prompt: ''
    })
    expect(wrapper.get('[role="status"]').text()).toContain('admin.accounts.openai.security.verdict.high')
    expect(wrapper.get('section').text()).toContain('header-counts-2-1')
    const [evidence, tasks] = wrapper.findAll('details')
    expect(evidence.text()).toContain(finding.detail)
    expect(evidence.text()).toContain('admin.accounts.openai.security.category.resource')
    expect(evidence.text()).toContain('admin.accounts.openai.security.category.promotion')
    expect(tasks.get('summary').text()).toBe('admin.accounts.openai.security.tasks')
    expect(tasks.findAll('li').map(item => item.text())).toEqual([
      '[1/3] 随机文本复述', '[2/3] 结构化输出', '[3/3] 代码理解'
    ])
    expect(wrapper.text()).not.toContain('admin.accounts.testCompleted')
    expect(wrapper.text()).not.toContain('untrusted output')
    expect(wrapper.find('img').exists()).toBe(false)

    await model.setValue('gpt-5.4')
    expect(wrapper.find('details').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('header-counts')
    await model.setValue('gpt-image-2')
    expect(mode.find('option[value="security"]').exists()).toBe(false)
    expect(wrapper.find('input[name="security-level"]').exists()).toBe(false)
  })

  it('深度模式显示 8 轮结论，切换检测强度后清空旧结果', async () => {
    const { wrapper, start } = await openSecurityCheck('oauth')
    expect(wrapper.text()).not.toContain('admin.accounts.openai.security.headers')
    await wrapper.get('input[value="deep"]').setValue()
    vi.mocked(global.fetch).mockResolvedValue(createStreamResponse([
      resultEvent({ ...quickReport, level: 'deep', total: 8, completed: 8, fixed_headers: 1, skipped_headers: 0 }),
      complete
    ]))
    await start.trigger('click')
    await flushPromises()
    expect(JSON.parse(vi.mocked(global.fetch).mock.calls[0][1]!.body as string).security_level).toBe('deep')
    expect(wrapper.text()).toContain('admin.accounts.openai.security.verdict.clear')
    expect(wrapper.text()).not.toContain('header-counts')
    expect(wrapper.find('details').exists()).toBe(false)
    await wrapper.get('input[value="quick"]').setValue()
    expect(wrapper.text()).not.toContain('admin.accounts.openai.security.verdict.clear')
  })

  it.each([
    [{ fixed_headers: 0, skipped_headers: 2 }, 'header-counts-0-2'],
    [{ fixed_headers: 3, skipped_headers: 0 }, 'header-counts-3-0'],
    [{ fixed_headers: 0, skipped_headers: 0 }, ''],
    [{ fixed_headers: 3 }, ''],
    [{ skipped_headers: 3 }, '']
  ] as const)('API Key 请求头统计仅显示完整且非空的配置 %j', async (headers, summary) => {
    const { wrapper, start } = await openSecurityCheck()
    vi.mocked(global.fetch).mockResolvedValue(createStreamResponse([resultEvent({ ...quickReport, ...headers }), complete]))
    await start.trigger('click')
    await flushPromises()
    const card = wrapper.get('section')
    if (summary) expect(card.text()).toContain(summary)
    else expect(card.text()).not.toContain('header-counts')
  })

  it('逐轮显示进度，关闭后中止请求并忽略迟到的结果', async () => {
    const { wrapper, mode, start } = await openSecurityCheck()
    let pending!: ReadableStreamDefaultController<Uint8Array>
    const stream = new ReadableStream<Uint8Array>({ start(controller) { pending = controller } })
    vi.mocked(global.fetch).mockResolvedValue({ ok: true, body: stream } as Response)
    await start.trigger('click')
    const encoder = new TextEncoder()
    pending.enqueue(encoder.encode('data: {"type":"status","text":"检查第 2/3 轮"}\n'))
    await flushPromises()
    expect(wrapper.text()).toContain('检查第 2/3 轮')
    expect(mode.element.disabled).toBe(true)
    expect(wrapper.get('fieldset').attributes('disabled')).toBeDefined()

    await wrapper.setProps({ show: false })
    expect(vi.mocked(global.fetch).mock.calls[0][1]!.signal?.aborted).toBe(true)
    await wrapper.setProps({ show: true })
    await flushPromises()
    pending.enqueue(encoder.encode(resultEvent(quickReport) + complete))
    pending.close()
    await flushPromises()
    expect(wrapper.text()).toContain('admin.accounts.readyToTest')
    expect(wrapper.text()).not.toContain('admin.accounts.testCompleted')
  })

  it('部分轮次失败时保留无法判断的结论和证据', async () => {
    const { wrapper, start } = await openSecurityCheck()
    const finding = { round: 3, category: 'incomplete', severity: 'inconclusive', detail: '响应未完成' }
    vi.mocked(global.fetch).mockResolvedValue(createStreamResponse([
      resultEvent({ ...quickReport, completed: 2, verdict: 'inconclusive', findings: [finding] }),
      complete
    ]))
    await start.trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="status"]').text()).toContain('admin.accounts.openai.security.verdict.inconclusive')
    expect(wrapper.get('details').text()).toContain(finding.detail)
    expect(wrapper.text()).not.toContain('admin.accounts.testCompleted')
  })

  it.each([
    ['缺少报告', [complete]],
    ['缺少结束事件', [resultEvent(quickReport)]],
    ['轮次不足却标为正常', [resultEvent({ ...quickReport, completed: 1 }), complete]],
    ['仅收到错误', ['data: {"type":"error","error":"channel unavailable"}\n', complete]]
  ] as const)('安全检测%s时不显示正常结论，允许重试', async (_, lines) => {
    const { wrapper, start } = await openSecurityCheck()
    vi.mocked(global.fetch).mockResolvedValue(createStreamResponse([...lines]))
    await start.trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('admin.accounts.openai.security.verdict.clear')
    expect(wrapper.text()).not.toContain('admin.accounts.testCompleted')
    expect(wrapper.text()).toContain('admin.accounts.retry')
    expect(wrapper.text()).toMatch(/security.incomplete|channel unavailable/)
  })
})
