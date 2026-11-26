<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import duckApiClient, { runLifecycle } from '@/api/client'
import { storeToRefs } from 'pinia'
import { useMessagesStore } from '@/stores/messages'
import AlertError from './AlertError.vue'

const { runControlState: snapshot } = storeToRefs(useMessagesStore())
const errorMsg = ref('')
const connectionError = ref('')
const busy = ref(false)
const enabledControlButtons = ref(false)
let refreshSequence = 0
let interval: number

async function refresh() {
  const sequence = ++refreshSequence
  try {
    const state = await runLifecycle.getRunControlState({}, { timeoutMs: 5000 })
    if (sequence === refreshSequence) {
      snapshot.value = state
      connectionError.value = ''
    }
  } catch (error) {
    if (sequence === refreshSequence) {
      snapshot.value = undefined
      connectionError.value = String(error)
    }
  }
}

function requestId() {
  // randomUUID is restricted to secure contexts. DUCK also serves local HTTP.
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 15) | 64
  bytes[8] = (bytes[8] & 63) | 128
  const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0,8),hex.slice(8,12),hex.slice(12,16),hex.slice(16,20),hex.slice(20)].join('-')
}

async function act(action: 'start' | 'stop' | 'abort' | 'restart') {
  if (busy.value) return
  const view = snapshot.value
  busy.value = true
  errorMsg.value = ''
  try {
    if (action === 'restart' && view) {
      const result = await duckApiClient.restartServices({ requestId: requestId(), expectedIdleRevision: view.revision })
      if (!result.success) throw new Error(result.message)
    } else if (view?.actions.includes(action)) {
      if (action === 'start') {
        await runLifecycle.prepareRun({ requestId: requestId(), expectedIdleRevision: view.revision })
      } else if (view.current) {
        const target = { requestId: requestId(), expectedRunInstanceId: view.current.runInstanceId }
        if (action === 'abort') await runLifecycle.abortPreparation(target)
        else await runLifecycle.stopRunInstance(target)
      }
    }
  } catch (error) {
    errorMsg.value = String(error)
  } finally {
    await refresh()
    busy.value = false
  }
}

let mounted = false
async function poll() {
  await refresh()
  if (mounted) interval = window.setTimeout(poll, 1500)
}
onMounted(() => {
  mounted = true
  void poll()
  window.addEventListener('focus', refresh)
  window.addEventListener('online', refresh)
})
onUnmounted(() => {
  mounted = false
  ++refreshSequence
  snapshot.value = undefined
  window.clearTimeout(interval)
  window.removeEventListener('focus', refresh)
  window.removeEventListener('online', refresh)
})
</script>

<template>
  <section aria-labelledby="run-control-heading" class="bg-slate-300 flex flex-col gap-2 w-fit m-2 p-2 rounded-md">
    <AlertError v-if="errorMsg" :text="`Error: ${errorMsg}`" />

    <div class="flex">
      <h2 id="run-control-heading" class="text-xl font-bold">Run control</h2>
      <div class="form-control mx-2">
        <label class="label flex gap-2" for="lock-controls">
          <input type="checkbox" v-model="enabledControlButtons" id="lock-controls" class="toggle toggle-md" />
          <span v-if="enabledControlButtons" class="label-text">Disable control</span>
          <span v-if="!enabledControlButtons" class="label-text">Enable control</span>
        </label>
      </div>
    </div>

    <AlertError v-if="connectionError" :text="`Run control unavailable: ${connectionError}`" />
    <div class="flex flex-col md:flex-row gap-2">
      <button data-testid="start-run-button" :disabled="!enabledControlButtons || busy || !snapshot?.actions.includes('start')" @click="act('start')" class="btn btn-success">Start run</button>
      <button data-testid="stop-run-button" :disabled="!enabledControlButtons || busy || !snapshot?.actions.includes('stop')" @click="act('stop')" class="btn btn-error">Stop run</button>
      <button v-if="snapshot?.actions.includes('abort')" data-testid="abort-run-button" :disabled="!enabledControlButtons || busy" @click="act('abort')" class="btn">Abort preparation</button>
      <button data-testid="restart-services-button" :disabled="!enabledControlButtons || busy || !snapshot || !['idle', 'unavailable'].includes(snapshot.phase)" @click="act('restart')" class="btn bg-amber-500 border-amber-600">Restart services</button>
    </div>
  </section>
</template>
