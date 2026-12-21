<script setup lang="ts">
import { computed } from 'vue'

const props = defineProps<{
  febs: { febId: number, channelMask: string }[]
  source: string
}>()
const origin = computed(() => {
  if (props.source === 'channel-mapping') return 'Run mapping'
  if (props.source === 'saved-layout') return 'Saved layout'
  if (props.source === 'next-daq') return 'NEXT DAQ'
  return props.source || 'Source unknown'
})
// Preserve all 64 bits, including channels above JS integer precision.
const bitsPerDigit = [0, 1, 1, 2, 1, 2, 2, 3, 1, 2, 2, 3, 2, 3, 3, 4]
const rows = computed(() => props.febs.map(feb => ({
  ...feb,
  count: [...feb.channelMask].reduce((n, digit) => n + bitsPerDigit[parseInt(digit, 16)], 0)
})))
const total = computed(() => rows.value.reduce((n, row) => n + row.count, 0))
</script>

<template>
  <details class="mt-1">
    <summary class="cursor-pointer">SiPM layout · {{ total }} channels · {{ origin }}</summary>
    <p v-if="!rows.length">No FEBs selected.</p>
    <div v-else class="max-h-44 overflow-auto">
      <table class="w-full text-left text-xs">
        <thead><tr><th>FEB</th><th>Channels</th><th>Enable mask (hex)</th></tr></thead>
        <tbody>
          <tr v-for="row in rows" :key="row.febId">
            <td>{{ row.febId }}</td><td>{{ row.count }}</td><td class="font-mono">{{ row.channelMask }}</td>
          </tr>
        </tbody>
      </table>
    </div>
  </details>
</template>
