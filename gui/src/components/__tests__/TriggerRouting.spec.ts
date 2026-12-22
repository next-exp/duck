import { flushPromises, mount } from '@vue/test-utils'
import { describe, expect, it } from 'vitest'
import { mockLifecycle } from '@/test/setup'
import { Acquisition } from '@/gen/lifecycle_pb'
import TriggerRouting from '../TriggerRouting.vue'

describe('Trigger routing', () => {
  it('shows all active streams, including code zero, and keeps historical instances separate', async () => {
    const current = new Acquisition({
      triggerLinks: [{sum: true}, {highGainMask: 0x80F}, {}, {}], triggerLinksSource: 'next-daq',
      runNumber: 52, triggerRoutingSource: 'next-daq',
      triggerRouting: { trg0Codes: [3], trg1Codes: [1], trg2Codes: [9] },
      sipmReadoutSource: 'next-daq',
      sipmReadout: { febs: [{ febId: 0, channelMask: '8000000000000001' }, { febId: 55, channelMask: 'FFFFFFFFFFFFFFFF' }] },
    })
    const wrapper = mount(TriggerRouting, { props: { current } })
    for (const route of ['Code 3 → trg0', 'Code 1 → trg1', 'Code 9 → trg2', 'NEXT DAQ']) {
      expect(wrapper.text()).toContain(route)
    }
    expect(wrapper.text()).toContain('SiPM layout · 66 channels · NEXT DAQ')
    expect(wrapper.text()).toContain('8000000000000001')
    expect(wrapper.text()).toContain('Trigger links · NEXT DAQ')
    expect(wrapper.text()).toContain('0x80F')
    expect(wrapper.get('tbody tr').text()).toContain('On')
    await wrapper.setProps({ current: undefined })
    expect(wrapper.text()).not.toContain('trg1')
    mockLifecycle.getRunRoutingHistory.mockResolvedValueOnce({runs: [
      new Acquisition({ runNumber: 51, runInstanceId: 'new', phase: 'stopped',
        sipmReadoutSource: 'next-daq', sipmReadout: { febs: [{ febId: 6, channelMask: 'FFFFFFFFFFFFFFFF' }] },
        triggerLinksSource: 'decoder-defaults', triggerRoutingSource: 'database-defaults', triggerRouting: {trg0Codes:[0]} }),
      new Acquisition({ runNumber: 51, runInstanceId: 'old', phase: 'failed' }),
    ]})
    await wrapper.get('input').setValue('51')
    await wrapper.get('form').trigger('submit')
    await flushPromises()
    expect(mockLifecycle.getRunRoutingHistory).toHaveBeenCalledWith({runNumber:51}, expect.anything())
    const [recent, old] = wrapper.findAll('article')
    expect(recent.text()).toContain('Database defaults')
    expect(recent.text()).toContain('SiPM layout · 64 channels · NEXT DAQ')
    expect(recent.text()).toContain('0 → trg0')
    expect(recent.text()).toContain('DUCK assumes BF low gain and SUM off')
    expect(old.text()).not.toContain('DUCK assumes')
    expect(old.text()).toContain('Routing not recorded')
    expect(old.text()).not.toContain('trg0')
    expect(old.text()).not.toContain('SiPM layout')
    await wrapper.get('input').setValue('50')
    expect(wrapper.findAll('article')).toHaveLength(0)
    wrapper.unmount()
  })
})
