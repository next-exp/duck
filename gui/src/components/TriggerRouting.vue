<script setup lang="ts">
import { ref, shallowRef } from 'vue'
import { runLifecycle } from '@/api/client'
import type { Acquisition, TriggerRouting } from '@/gen/lifecycle_pb'
import TriggerLinks from './TriggerLinks.vue'
import SipmReadout from './SipmReadout.vue'

type Routing = Pick<TriggerRouting, 'trg0Codes' | 'trg1Codes' | 'trg2Codes'>
type RoutingSummary = Pick<Acquisition, 'triggerRoutingSource' | 'sipmReadoutSource'> & {
  triggerRouting?: Routing
  triggerLinks?: { highGainMask: number, sum: boolean }[]
  triggerLinksSource?: string
  sipmReadout?: { febs: { febId: number, channelMask: string }[] }
}
const props = defineProps<{ current?: RoutingSummary, latestRun?: number }>()
const number = ref<number | ''>('')
const pending = ref(false)
const history = shallowRef<Acquisition[]>()
const error = ref('')

function prefill() {
  if (!number.value && props.latestRun) number.value = props.latestRun
}

function streams(routing: Routing) {
  return [routing.trg0Codes, routing.trg1Codes, routing.trg2Codes]
    .map((codes, i) => ({ name: 'trg' + i, codes }))
    .filter(stream => stream.codes?.length)
}
function source(run: RoutingSummary) {
  if (run.triggerRoutingSource === 'next-daq') return 'NEXT DAQ'
  if (run.triggerRoutingSource === 'database-defaults') return 'Database defaults'
  return run.triggerRoutingSource || 'Source unknown'
}
async function lookup() {
  if (pending.value || !number.value) return
  pending.value = true
  history.value = undefined
  error.value = ''
  try {
    const result = await runLifecycle.getRunRoutingHistory({ runNumber: number.value }, { timeoutMs: 5000 })
    history.value = result.runs
  } catch (e) {
    error.value = 'Unable to load routing history. ' + String(e)
  } finally {
    pending.value = false
  }
}
</script>

<template>
  <div class="text-sm max-w-lg" aria-label="Trigger routing">
    <div v-if="current" class="rounded bg-white/70 p-2 mb-1">
      <strong>Current trigger routing</strong>
      <template v-if="current.triggerRouting">
        <span> · {{ source(current) }}</span>
        <div class="flex flex-wrap gap-2 mt-1">
          <span v-for="s in streams(current.triggerRouting)" :key="s.name" class="rounded border bg-white px-2 py-1">
            {{ s.codes.length === 1 ? 'Code' : 'Codes' }} {{ s.codes.join(', ') }} → <strong>{{ s.name }}</strong>
          </span>
        </div>
      </template>
      <span v-else> · Routing not recorded</span>
      <TriggerLinks :links="current.triggerLinks" :source="current.triggerLinksSource" />
      <SipmReadout v-if="current.sipmReadout" :febs="current.sipmReadout.febs" :source="current.sipmReadoutSource" />
    </div>
    <details @toggle="prefill">
      <summary class="cursor-pointer font-semibold">Trigger routing history</summary>
      <form class="flex flex-wrap items-end gap-2 py-2" @submit.prevent="lookup">
        <label>Run number
          <input v-model.number="number" type="number" min="1" max="2147483647" required
            class="input input-sm w-28 ml-1" :disabled="pending" @input="history = undefined; error = ''" />
        </label>
        <button class="btn btn-sm" type="submit" :disabled="pending || !number">{{ pending ? 'Loading…' : 'Look up' }}</button>
      </form>
      <p v-if="error" role="alert" class="text-red-800 break-words">{{ error }}</p>
      <p v-else-if="history?.length === 0" role="status">No recorded instances for this run.</p>
      <div v-else-if="history" class="max-h-64 overflow-auto grid gap-2" aria-live="polite">
        <p v-if="history.length === 20">Showing the 20 most recent instances.</p>
        <article v-for="run in history" :key="run.runInstanceId" class="bg-white/70 rounded p-2">
          <strong>Run {{ run.runNumber }} · {{ run.phase }}</strong>
          <time v-if="run.createdAt" :datetime="run.createdAt"> · {{ new Date(run.createdAt).toLocaleString() }}</time>
          <div class="font-mono text-xs break-all">{{ run.runInstanceId }}</div>
          <div v-if="run.triggerRouting" class="mt-1 flex flex-wrap gap-x-3">
            <span>{{ source(run) }}</span>
            <span v-for="s in streams(run.triggerRouting)" :key="s.name">
              {{ s.codes.join(', ') }} → <strong>{{ s.name }}</strong>
            </span>
          </div>
          <p v-else>Routing not recorded</p>
          <TriggerLinks :links="run.triggerLinks" :source="run.triggerLinksSource" />
          <SipmReadout v-if="run.sipmReadout" :febs="run.sipmReadout.febs" :source="run.sipmReadoutSource" />
        </article>
      </div>
    </details>
  </div>
</template>
