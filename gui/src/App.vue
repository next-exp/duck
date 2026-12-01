<script setup lang="ts">
import { onMounted, onUnmounted } from 'vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'

const route = useRoute()
// The embedding application can distinguish these routes from an older SPA
// fallback or a login page. Only reply to the window hosting this document.
function identifyPanel(event: MessageEvent) {
  if (route.meta.panel && window.parent !== window && event.source === window.parent &&
      event.origin !== 'null' && event.data?.type === 'duck.panel.identify') {
    window.parent.postMessage({ type: 'duck.panel.ready', panel: route.meta.panel }, event.origin)
  }
}
onMounted(() => window.addEventListener('message', identifyPanel))
onUnmounted(() => window.removeEventListener('message', identifyPanel))

const enableTestDevices = import.meta.env.VITE_ENABLE_TEST_DEVICES === 'true'
</script>

<template>
  <header v-if="!route.meta.panel">
    <div class="wrapper">
      <div class="navbar bg-base-300">
        <div class="flex-1">
          <RouterLink to="/" class="btn btn-ghost text-xl">NEXT Duck</RouterLink>
        </div>
        <div class="flex-none">
          <ul class="menu menu-horizontal px-1">
            <li>
              <RouterLink to="/">Data taking</RouterLink>
            </li>
            <li>
              <RouterLink to="/detector">Configuration</RouterLink>
            </li>
            <li v-if="enableTestDevices">
              <RouterLink to="/test-devices">Test Devices</RouterLink>
            </li>
          </ul>
        </div>
      </div>
    </div>
  </header>
  <RouterView />
</template>