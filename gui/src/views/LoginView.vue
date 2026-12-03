<script setup lang="ts">
import { ref } from 'vue'
import { useRouter } from 'vue-router'
import { ConnectError } from '@connectrpc/connect'
import { login } from '@/api/session'

const router = useRouter()
const username = ref(''), password = ref(''), error = ref(''), busy = ref(false)
async function submit() {
  busy.value = true
  error.value = ''
  try {
    await login(username.value, password.value)
    await router.replace({ name: 'home' })
  }
  catch (e) { error.value = ConnectError.from(e).rawMessage }
  finally { password.value = ''; busy.value = false }
}
</script>
<template>
  <main class="max-w-sm mx-auto p-4">
    <form class="card bg-base-200 p-6 gap-4" @submit.prevent="submit">
      <h1 class="text-xl font-bold">Sign in to DUCK</h1>
      <label class="form-control">Username<input v-model="username" required autocomplete="username" class="input input-bordered" /></label>
      <label class="form-control">Password<input v-model="password" required type="password" autocomplete="current-password" class="input input-bordered" /></label>
      <p v-if="error" role="alert" class="text-error">{{ error }}</p>
      <button class="btn btn-primary" :disabled="busy">Sign in</button>
    </form>
  </main>
</template>
