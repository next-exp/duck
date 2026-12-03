<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import dayjs from 'dayjs'

defineProps<{ label: string }>()
const timestamp = defineModel<number | null>({ required: true })
const input = ref('')

const choices = computed(() => {
  const first = Date.parse(input.value)
  if (!Number.isFinite(first)) return []
  // datetime-local supplies wall-clock fields. A spring-forward gap has no
  // matching instant, even though Date.parse rolls it into the following hour.
  const wallTime = Date.parse(input.value + 'Z')
  const offset = (time: number) => new Date(time).getTimezoneOffset() * 60_000
  const matches = (time: number) => time - offset(time) === wallTime
  if (!matches(first)) return []
  // Date.parse picks the first occurrence when clocks turn back. Check the
  // next day's offset for a second match, including half-hour clock changes.
  const later = first + offset(first + 86_400_000) - offset(first)
  return later > first && matches(later) ? [first, later] : [first]
})

watch(timestamp, value => {
  if (value !== null && !choices.value.includes(value)) {
    input.value = dayjs(value).format('YYYY-MM-DDTHH:mm:ss.SSS')
  }
}, { immediate: true })

function edit(event: Event) {
  input.value = (event.target as HTMLInputElement).value
  const previous = timestamp.value
  const preferred = previous === null ? undefined : choices.value.find(time =>
    new Date(time).getTimezoneOffset() === new Date(previous).getTimezoneOffset())
  timestamp.value = preferred ?? choices.value[0] ?? null
}
</script>

<template>
  <div class="text-sm">
    <label>{{ label }}<input :value="input" type="datetime-local" step="0.001" required :aria-invalid="!!input && !choices.length"
      class="input input-bordered input-sm block" @input="edit" /></label>
    <select v-if="choices.length === 2" v-model="timestamp" :aria-label="label + ' occurrence'" class="select select-bordered select-sm">
      <option :value="choices[0]">First occurrence</option>
      <option :value="choices[1]">Second occurrence</option>
    </select>
    <span v-if="input && !choices.length" role="alert">This time does not exist in your time zone.</span>
  </div>
</template>
