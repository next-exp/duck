<script setup lang="ts">
import { useMessagesStore } from "@/stores/messages";
import AlertError from './AlertError.vue';
import { storeToRefs } from 'pinia'

const store = useMessagesStore()
const { status, runNumber, runControlState, errorStates, errorRunNumber } = storeToRefs(store)
</script>

<template>
  <div data-testid="status-container" class="bg-slate-300 flex flex-col gap-2 w-fit m-2 p-2 px-4 rounded-md">
  <AlertError v-if="errorStates" :text="`Error: ${errorStates}`" />
  <AlertError v-if="errorRunNumber" :text="`Error: ${errorRunNumber}`" />
    <h2 class="text-xl font-bold">Status</h2>
    <div class="flex-col gap-2" role="status">
      <p><span class="font-bold">State:</span> {{ runControlState?.phase.toUpperCase() ?? status }}</p>
      <p><span class="font-bold">Run number:</span> {{ runControlState?.current?.runNumber ?? runControlState?.latestOperation?.runNumber ?? runNumber }}</p>
    </div>
    <AlertError v-if="runControlState?.detail" :text="runControlState.detail" />
  </div>
</template>
