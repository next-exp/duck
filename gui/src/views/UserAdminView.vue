<script setup lang="ts">
import { computed, onMounted, ref, shallowRef } from 'vue'
import { Code, ConnectError } from '@connectrpc/connect'
import { authClient, checkIdentity } from '@/api/session'
import type { Account, ServiceToken } from '@/gen/auth_pb'

const users = shallowRef<Account[]>([]), tokens = shallowRef<ServiceToken[]>([])
const username = ref(''), selected = ref(''), password = ref('')
const revision = ref('')
const roles = ref<string[]>([]), service = ref(false), disabled = ref(false)
const target = ref(''), label = ref(''), days = ref(365), issued = ref('')
const error = ref(''), busy = ref(false), notice = ref('')
const services = computed(() => users.value.filter(u => u.serviceAccount && !u.disabled))
const choices = [{id:'run_control', label:'Start and stop runs'}, {id:'configuration',label:'Configuration management'}, {id:'user_admin',label:'User administration'}]
function edit(name: string) {
  const u = users.value.find(entry => entry.username === name)
  selected.value = u?.username ?? ''
  revision.value = u?.revision ?? ''
  username.value = selected.value
  password.value = ''
  roles.value = [...(u?.roles ?? [])]
  service.value = u?.serviceAccount ?? false
  disabled.value = u?.disabled ?? false
}
async function load() {
  const [accounts, credentials] = await Promise.all([authClient.listUsers({}), authClient.listServiceTokens({})])
  users.value = accounts.users
  tokens.value = credentials.tokens
  if (!services.value.some(u => u.username === target.value)) target.value = services.value[0]?.username ?? ''
}
async function perform(action: () => Promise<void>, message = '') {
  if (busy.value) return
  busy.value = true
  error.value = ''; notice.value = ''; issued.value = ''
  try { await action(); await load(); notice.value = message }
  catch (e) {
    const failure = ConnectError.from(e)
    error.value = failure.rawMessage
    if (failure.code === Code.Aborted) {
      try {
        await load()
        edit(selected.value)
        error.value = 'This account changed. Review the refreshed settings before saving again.'
      } catch (reloadError) {
        error.value = failure.rawMessage + ' ' + ConnectError.from(reloadError).rawMessage
      }
    }
  }
  finally { busy.value = false }
}
function save() {
  void perform(async () => {
    const user = await authClient.saveUser({create: !selected.value, password: password.value,
      user:{username:username.value,revision:revision.value,roles:roles.value.filter(r => !(service.value && r === 'user_admin')),disabled:disabled.value,serviceAccount:service.value}})
    password.value = ''
    selected.value = user.username
    revision.value = user.revision
    await checkIdentity()
  }, 'User saved.')
}
function remove() {
  if (window.confirm('Delete ' + selected.value + ' and revoke all their credentials?')) {
    void perform(async () => { await authClient.deleteUser({username:selected.value,revision:revision.value}); edit(''); await checkIdentity() }, 'User deleted.')
  }
}
function issue() {
  void perform(async () => {
    issued.value = (await authClient.createServiceToken({username:target.value,label:label.value,validDays:days.value})).token
    label.value = ''
  })
}
function revoke(token: ServiceToken) {
  if (window.confirm('Revoke ' + token.label + ' for ' + token.username + '?')) {
    void perform(async () => { await authClient.revokeServiceToken({id:token.id}) }, 'Token revoked.')
  }
}
onMounted(() => perform(async () => {}))
</script>
<template>
  <main class="max-w-3xl mx-auto p-4 space-y-4">
    <h1 class="text-2xl font-bold">User administration</h1>
    <p v-if="error" role="alert" class="alert alert-error">{{ error }}</p>
    <p v-if="notice" role="status" class="alert alert-success">{{ notice }}</p>
    <form class="card bg-base-200 p-4 gap-3" @submit.prevent="save">
      <h2 class="text-xl font-bold">Accounts</h2>
      <label class="form-control">Account<select aria-label="Account" class="select select-bordered" :value="selected" @change="edit(($event.target as HTMLSelectElement).value)">
        <option value="">New account</option><option v-for="u in users" :key="u.username">{{ u.username }}</option>
      </select></label>
      <label class="form-control">Username<input class="input input-bordered" v-model="username" required maxlength="64" :disabled="!!selected" /></label>
      <label><input class="checkbox align-middle" v-model="service" type="checkbox" :disabled="!!selected" /> Service account</label>
      <label v-if="!service" class="form-control">{{ selected ? 'New password (leave blank to keep)' : 'Password' }}
        <input v-model="password" class="input input-bordered" type="password" autocomplete="new-password"
          pattern="[\s\S]{6,63}" aria-describedby="password-length" :required="!selected" /></label>
      <small v-if="!service" id="password-length">Use 6 to 63 characters.</small>
      <fieldset class="flex flex-col gap-2"><legend class="font-bold">Roles</legend>
        <label><input class="checkbox align-middle" type="checkbox" checked disabled /> Read only</label>
        <label v-for="choice in choices.filter(c => !service || c.id !== 'user_admin')" :key="choice.id">
          <input class="checkbox align-middle" v-model="roles" type="checkbox" :value="choice.id" /> {{ choice.label }}
        </label>
      </fieldset>
      <label><input v-model="disabled" type="checkbox" class="checkbox align-middle" /> Disable account and revoke credentials</label>
      <div class="flex gap-2"><button class="btn btn-primary" :disabled="busy">Save user</button>
        <button v-if="selected" type="button" class="btn btn-error" :disabled="busy" @click="remove">Delete user</button></div>
    </form>
    <section class="card bg-base-200 p-4 gap-3">
      <h2 class="text-xl font-bold">Service tokens</h2>
      <form v-if="services.length" class="grid gap-2" @submit.prevent="issue">
        <label class="form-control">Service account<select aria-label="Service account" v-model="target" class="select select-bordered"><option v-for="u in services" :key="u.username">{{ u.username }}</option></select></label>
        <label class="form-control">Token label<input v-model="label" required maxlength="100" class="input input-bordered" /></label>
        <label class="form-control">Lifetime in days<input v-model.number="days" required type="number" min="1" max="36525" class="input input-bordered" /></label>
        <button class="btn btn-primary w-fit" :disabled="busy">Issue token</button>
      </form>
      <p v-else>Create an enabled service account to issue a token.</p>
      <label v-if="issued" class="form-control">Copy this token now. It is shown once.
        <input :value="issued" readonly class="input input-bordered font-mono" @focus="($event.target as HTMLInputElement).select()" /></label>
      <ul class="divide-y"><li v-for="t in tokens" :key="t.id" class="py-2 flex gap-2 items-center flex-wrap">
        <strong>{{ t.label }}</strong> {{ t.username }} · Expires {{ new Date(t.expiresAt).toLocaleDateString() }}
        <button class="btn btn-sm" :disabled="busy" @click="revoke(t)">Revoke token</button>
      </li></ul>
    </section>
  </main>
</template>
