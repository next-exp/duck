<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { authMode, can, checkIdentity, currentUser, initializeAuth, logout } from '@/api/session'
import LoginView from '@/views/LoginView.vue'
import { RouterLink, RouterView, useRoute } from 'vue-router'

const route = useRoute()
const error = ref('')
async function signOut() {
  try { await logout() } catch { error.value = 'Sign-out failed. Check the connection and try again.' }
}
function onFocus() { void checkIdentity().catch(() => {}) }
onMounted(() => { void initializeAuth(); window.addEventListener('focus', onFocus) })
onUnmounted(() => window.removeEventListener('focus', onFocus))
const enableTestDevices = import.meta.env.VITE_ENABLE_TEST_DEVICES === 'true'
</script>

<template>
  <header>
    <div class="wrapper">
      <div class="navbar bg-base-300">
        <div class="flex-1">
          <RouterLink to="/" class="btn btn-ghost text-xl">NEXT Duck</RouterLink>
        </div>
        <div v-if="can('read')" class="flex-none">
          <ul class="menu menu-horizontal px-1">
            <li>
              <RouterLink to="/">Data taking</RouterLink>
            </li>
            <li v-if="can('configuration')">
              <RouterLink to="/detector">Configuration</RouterLink>
            </li>
            <li v-if="enableTestDevices">
              <RouterLink to="/test-devices">Test Devices</RouterLink>
            </li>
            <li v-if="can('user_admin')"><RouterLink to="/users">Users</RouterLink></li>
            <li v-if="currentUser"><button @click="signOut">Sign out ({{ currentUser.username }})</button></li>
          </ul>
        </div>
      </div>
    </div>
  </header>
  <p v-if="error" role="alert" class="alert alert-error">{{ error }}</p>
  <main v-if="!authMode.ready" class="p-4">
    <p v-if="authMode.error" role="alert">Cannot check DUCK authentication. {{ authMode.error }} <button class="btn" @click="initializeAuth">Retry</button></p>
    <p v-else role="status">Connecting to DUCK…</p>
  </main>
  <LoginView v-else-if="authMode.enabled && !currentUser" />
  <main v-else-if="!can(String(route.meta.role || 'read'))" class="p-4">
    <p>This page requires another role. <RouterLink class="link" to="/">Go to data taking</RouterLink></p>
  </main>
  <RouterView v-else />
</template>