import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { mount, VueWrapper } from '@vue/test-utils'
import { createPinia } from 'pinia'
import RunControl from '../RunControl.vue'
import { flushPromises, createMockConnectRPCResponse, createMockConnectRPCError } from '@/test/utils'
import { mockDuckApiClient, mockLifecycle } from '@/test/setup'

describe('RunControl Component', () => {
  let wrapper: VueWrapper<any>
  const idle = { revision: 'idle-revision', phase: 'idle', actions: ['start','restart'] }
  const active = { revision: 'active-revision', phase: 'ready', actions: ['stop'], current: {runNumber: 52, runInstanceId: 'original-instance', services: []} }
  async function show(state: object) {
    mockLifecycle.getRunControlState.mockResolvedValue(state)
    window.dispatchEvent(new Event('focus'))
    await flushPromises()
  }
  afterEach(() => wrapper.unmount())
  beforeEach(async () => {
    const pinia = createPinia()
    vi.clearAllMocks()
    mockLifecycle.getRunControlState.mockResolvedValue(idle)
    // Create the component
    wrapper = mount(RunControl, {
      global: {
        plugins: [pinia],
        stubs: {
          AlertError: true,
          'font-awesome-icon': true
        }
      }
    })

    // Enable the control buttons by toggling the checkbox
    const toggle = wrapper.find('input[type="checkbox"]')
    await toggle.setValue(true)
    await wrapper.vm.$nextTick()
  })

  describe('rendering', () => {
    it('should render the component correctly', () => {
      expect(wrapper.find('h2').text()).toBe('Run control')
      expect(wrapper.find('button[data-testid="start-run-button"]').exists()).toBe(true)
      expect(wrapper.find('button[data-testid="stop-run-button"]').exists()).toBe(true)
      expect(wrapper.find('button[data-testid="restart-services-button"]').exists()).toBe(true)
    })

    it('should have proper button labels', () => {
      expect(wrapper.find('button[data-testid="start-run-button"]').text()).toBe('Start run')
      expect(wrapper.find('button[data-testid="stop-run-button"]').text()).toBe('Stop run')
      expect(wrapper.find('button[data-testid="restart-services-button"]').text()).toBe('Restart services')
    })
  })

  describe('button interactions', () => {
    it('should call start API when start button clicked', async () => {
      vi.clearAllMocks() // Clear mocks from initialization
      mockLifecycle.prepareRun.mockResolvedValue(createMockConnectRPCResponse({}))

      const startButton = wrapper.find('button[data-testid="start-run-button"]')
      await startButton.trigger('click')
      await flushPromises()

      expect(mockLifecycle.prepareRun).toHaveBeenCalledWith({requestId:expect.any(String),expectedIdleRevision:idle.revision})
    })

    it('should call stop API when stop button clicked', async () => {
      vi.clearAllMocks() // Clear mocks from initialization
      mockLifecycle.stopRunInstance.mockResolvedValue(createMockConnectRPCResponse({}))

      await show(active)
      const stopButton = wrapper.find('button[data-testid="stop-run-button"]')
      await stopButton.trigger('click')
      await flushPromises()

      expect(mockLifecycle.stopRunInstance).toHaveBeenCalledWith({requestId:expect.any(String),expectedRunInstanceId:"original-instance"})
    })

    it('sends a restart only after confirmation', async () => {
      vi.clearAllMocks() // Clear mocks from initialization
      mockDuckApiClient.restartServices.mockResolvedValue({success:true})

      const restartButton = wrapper.find('button[data-testid="restart-services-button"]')
      await restartButton.trigger('click')
      await flushPromises()

      expect(wrapper.get('dialog').element.open).toBe(true)
      expect(mockDuckApiClient.restartServices).not.toHaveBeenCalled()
      await wrapper.get('dialog button').trigger('click')
      expect(wrapper.get('dialog').element.open).toBe(false)
      expect(mockDuckApiClient.restartServices).not.toHaveBeenCalled()
      await restartButton.trigger('click')
      await wrapper.get('dialog button:last-child').trigger('click')
      expect(mockDuckApiClient.restartServices).toHaveBeenCalledOnce()
      expect(mockDuckApiClient.restartServices).toHaveBeenCalledWith({requestId: expect.any(String), expectedIdleRevision: idle.revision, recoverUnresponsive:true})
    })

    it('binds recovery confirmation to the failed run and invalidates a stale dialog', async () => {
      await show(active)
      const restart = wrapper.get('[data-testid="restart-services-button"]')
      expect(restart.element.disabled).toBe(true)
      const failed = {...active, phase:'failing', actions:['restart']}
      await show(failed)
      await restart.trigger('click')
      expect(wrapper.get('dialog').text()).toContain('run 52')
      await show({...active, revision:'different'})
      expect(wrapper.get('dialog button:last-child').element.disabled).toBe(true)
      await wrapper.get('dialog button:last-child').trigger('click')
      expect(mockDuckApiClient.restartServices).not.toHaveBeenCalled()
      await wrapper.get('dialog button').trigger('click')
      await show(failed)
      await restart.trigger('click')
      await wrapper.get('dialog button:last-child').trigger('click')
      expect(mockDuckApiClient.restartServices).toHaveBeenCalledWith({requestId:expect.any(String),expectedIdleRevision:active.revision,expectedRunInstanceId:'original-instance',recoverUnresponsive:true})
    })
  })

  describe('error handling', () => {
    it('should handle start run error correctly', async () => {
      vi.clearAllMocks() // Clear mocks from initialization
      const errorMessage = 'Start failed'
      mockLifecycle.prepareRun.mockRejectedValue(createMockConnectRPCError(errorMessage))

      const startButton = wrapper.find('button[data-testid="start-run-button"]')
      await startButton.trigger('click')
      await flushPromises()
      await wrapper.vm.$nextTick()

      // Error should be stored in the component's errorMsg ref
      expect(wrapper.vm.errorMsg).toContain(errorMessage)
    })

    it('should handle stop run error correctly', async () => {
      vi.clearAllMocks() // Clear mocks from initialization
      const errorMessage = 'Stop failed'
      mockLifecycle.stopRunInstance.mockRejectedValue(createMockConnectRPCError(errorMessage))

      await show(active)
      const stopButton = wrapper.find('button[data-testid="stop-run-button"]')
      await stopButton.trigger('click')
      await flushPromises()
      await wrapper.vm.$nextTick()

      // Error should be stored in the component's errorMsg ref
      expect(wrapper.vm.errorMsg).toContain(errorMessage)
    })
  })

  it('recovers preparation after reload and targets abort without a Start request ID', async () => {
    wrapper.unmount()
    mockLifecycle.getRunControlState.mockResolvedValue({...active,phase:'preparing',actions:['abort']})
    wrapper = mount(RunControl)
    await flushPromises()
    await wrapper.get('input').setValue(true)
    await wrapper.get('[data-testid="abort-run-button"]').trigger('click')
    expect(mockLifecycle.abortPreparation).toHaveBeenCalledWith({requestId:expect.any(String),expectedRunInstanceId:'original-instance'})
  })

  it('refreshes after a mismatch and leaves the newer run for a separate click', async () => {
    await show(active)
    mockLifecycle.stopRunInstance.mockRejectedValueOnce(new Error('instance changed'))
    mockLifecycle.getRunControlState.mockResolvedValue({...active,current:{...active.current,runInstanceId:'new-instance'}})
    await wrapper.get('[data-testid="stop-run-button"]').trigger('click')
    await flushPromises()
    expect(mockLifecycle.stopRunInstance).toHaveBeenCalledTimes(1)
  })

  describe('control toggle', () => {
    it('should toggle control buttons state', async () => {
      const toggle = wrapper.find('input[type="checkbox"]')

      // Initially enabled (from beforeEach)
      expect(toggle.element.checked).toBe(true)
      expect(wrapper.text()).toContain('Disable control')

      // Disable controls
      await toggle.setValue(false)
      await wrapper.vm.$nextTick()
      expect(toggle.element.checked).toBe(false)
      expect(wrapper.text()).toContain('Enable control')

      // Re-enable controls
      await toggle.setValue(true)
      await wrapper.vm.$nextTick()
      expect(toggle.element.checked).toBe(true)
      expect(wrapper.text()).toContain('Disable control')
    })
  })

  it('blocks all controls on a fresh page until the restart completes', async () => {
    wrapper.unmount()
    mockLifecycle.getRunControlState.mockResolvedValue({
      phase: 'restarting', actions: [], latestOperation: { restartTargets: [
        { name: 'gdc-1', role: 'gdc', host: 'worker-1', state: 'restarting' }
      ] }
    })
    wrapper = mount(RunControl)
    await flushPromises()
    await wrapper.get('input').setValue(true)
    for (const button of wrapper.findAll('button[data-testid]')) expect(button.element.disabled).toBe(true)
    await show(idle)
    expect(wrapper.get('[data-testid="start-run-button"]').attributes('disabled')).toBeUndefined()
  })

  describe('button states', () => {
    it('should have data-test-id attributes on all buttons', () => {
      const buttons = wrapper.findAll('button[data-testid]')
      expect(buttons).toHaveLength(3)

      const startButton = wrapper.find('button[data-testid="start-run-button"]')
      const stopButton = wrapper.find('button[data-testid="stop-run-button"]')
      const restartButton = wrapper.find('button[data-testid="restart-services-button"]')

      expect(startButton.exists()).toBe(true)
      expect(stopButton.exists()).toBe(true)
      expect(restartButton.exists()).toBe(true)
    })
  })

  describe('accessibility', () => {
    it('should have proper form labeling for toggle', () => {
      const toggle = wrapper.find('input[type="checkbox"]')
      expect(toggle.attributes('id')).toBe('lock-controls')

      const label = wrapper.find('label[for="lock-controls"]')
      expect(label.exists()).toBe(true)
    })

    it('should have descriptive button text', () => {
      const buttons = wrapper.findAll('button')
      const buttonLabels = buttons.map(button => button.text())

      expect(buttonLabels).toContain('Start run')
      expect(buttonLabels).toContain('Stop run')
      expect(buttonLabels).not.toContain('Force stop')
      expect(buttonLabels).toContain('Restart services')
    })
  })
})