<script setup lang="ts">
defineProps<{
  links?: { highGainMask: number, sum: boolean }[]
  source?: string
}>()
</script>

<template>
  <p v-if="source === 'decoder-defaults'" class="mt-1 text-amber-900">
    No trigger link settings supplied. DUCK assumes BF low gain and SUM off.
    High-gain and SUM hits may be misidentified.
  </p>
  <details v-else-if="links?.length" class="mt-1">
    <summary class="cursor-pointer">Trigger links · {{ source === 'next-daq' ? 'NEXT DAQ' : 'Source unknown' }}</summary>
    <table class="w-full text-left text-xs">
      <thead><tr><th>Link</th><th>SUM on slot 11</th><th>BF high-gain mask</th></tr></thead>
      <tbody>
        <tr v-for="(link, i) in links" :key="i">
          <td>{{ i }}</td>
          <td>{{ link.sum ? 'On' : 'Off' }}</td>
          <td class="font-mono">0x{{ link.highGainMask.toString(16).toUpperCase().padStart(3, '0') }}</td>
        </tr>
      </tbody>
    </table>
  </details>
</template>
