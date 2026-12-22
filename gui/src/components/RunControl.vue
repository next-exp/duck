<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import duckApiClient, { runLifecycle } from '@/api/client'
import { storeToRefs } from 'pinia'
import { useMessagesStore } from '@/stores/messages'
import AlertError from './AlertError.vue'
import TriggerRouting from './TriggerRouting.vue'

withDefaults(defineProps<{canControl?: boolean}>(), {canControl: true})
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

const restartDialog = ref<HTMLDialogElement>()
const restartSelection = ref<{revision?: string, instance?: string, run?: number}>()
const canRestart = computed(() => snapshot.value?.actions.includes('restart') ?? Boolean(connectionError.value))
const selectionIsCurrent = computed(() => canRestart.value &&
  restartSelection.value?.revision === snapshot.value?.revision &&
  restartSelection.value?.instance === snapshot.value?.current?.runInstanceId)

function openRestartDialog() {
  if (!enabledControlButtons.value || busy.value || !canRestart.value) return
  const view = snapshot.value
  restartSelection.value = { revision: view?.revision, instance: view?.current?.runInstanceId, run: view?.current?.runNumber }
  restartDialog.value?.showModal()
}

async function confirmRestart() {
  if (!restartSelection.value || !enabledControlButtons.value || busy.value || !selectionIsCurrent.value) return
  const {revision, instance} = restartSelection.value
  restartSelection.value = undefined
  restartDialog.value?.close()
  busy.value = true
  errorMsg.value = ''
  try {
    const result = await duckApiClient.restartServices({
      requestId: requestId(), expectedIdleRevision: revision, expectedRunInstanceId: instance, recoverUnresponsive: true,
    })
    if (!result.success) throw new Error(result.message)
  } catch (error) {
    errorMsg.value = String(error)
  } finally {
    await refresh()
    busy.value = false
  }
}

async function act(action: 'start' | 'stop' | 'abort') {
  if (busy.value) return
  const view = snapshot.value
  busy.value = true
  errorMsg.value = ''
  try {
    if (view?.actions.includes(action)) {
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
      <div v-if="canControl" class="form-control mx-2">
        <label class="label flex gap-2" for="lock-controls">
          <input type="checkbox" v-model="enabledControlButtons" id="lock-controls" class="toggle toggle-md" />
          <span v-if="enabledControlButtons" class="label-text">Disable control</span>
          <span v-if="!enabledControlButtons" class="label-text">Enable control</span>
        </label>
      </div>
    </div>

    <AlertError v-if="connectionError" :text="`Run control unavailable: ${connectionError}`" />
    <div v-if="canControl" class="flex flex-col md:flex-row gap-2">
      <button data-testid="start-run-button" :disabled="!enabledControlButtons || busy || !snapshot?.actions.includes('start')" @click="act('start')" class="btn btn-success">Start run</button>
      <button data-testid="stop-run-button" :disabled="!enabledControlButtons || busy || !snapshot?.actions.includes('stop')" @click="act('stop')" class="btn btn-error">Stop run</button>
      <button v-if="snapshot?.actions.includes('abort')" data-testid="abort-run-button" :disabled="!enabledControlButtons || busy" @click="act('abort')" class="btn">Abort preparation</button>
      <span class="flex flex-col" :title="!enabledControlButtons ? 'Enable control to restart services' : snapshot?.phase === 'restarting' ? 'A service restart is already in progress' : !canRestart ? 'Restart is available when idle or when run cleanup fails or stalls' : undefined">
        <button data-testid="restart-services-button" :disabled="!enabledControlButtons || busy || !canRestart" @click="openRestartDialog" class="btn bg-amber-500 border-amber-600">Restart services</button>
      </span>
    </div>
    <TriggerRouting :current="snapshot?.current" :latest-run="snapshot?.current?.runNumber || snapshot?.latestOperation?.runNumber" />
    <dialog v-if="canControl" ref="restartDialog" class="modal" aria-labelledby="restart-title" aria-describedby="restart-description" @close="restartSelection = undefined">
      <div class="modal-box">
        <h3 id="restart-title" class="text-xl font-bold">Restart acquisition services?</h3>
        <p id="restart-description" class="py-3">
          {{ restartSelection?.instance ? `Restart the GDCs and LDCs for run ${restartSelection.run} during cleanup? Some final statistics may be unavailable.` : 'Restart the enabled GDCs and LDCs? Run start is unavailable until the restart is resolved.' }}
        </p>
        <p v-if="restartSelection && !selectionIsCurrent" role="status">Run control changed. Close this dialog and check the current status.</p>
        <div class="modal-action">
          <button type="button" class="btn" autofocus @click="restartDialog?.close()">Cancel</button>
          <button type="button" class="btn bg-amber-500" :disabled="!enabledControlButtons || busy || !selectionIsCurrent" @click="confirmRestart">Confirm restart</button>
        </div>
      </div>
    </dialog>
  </section>
</template>

<style scoped>
dialog:not([open]) {
  display: none;
}
</style>
