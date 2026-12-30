<template>
  <section
    class="mb-6 space-y-3 rounded-lg border border-gray-200 p-4 dark:border-dark-600"
    aria-labelledby="feishu-title"
  >
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 id="feishu-title" class="text-sm font-semibold">{{ v('bot') }}</h3>
      <span
        class="text-xs"
        :class="snapshot.configured ? 'text-emerald-700 dark:text-emerald-400' : 'text-gray-500'"
        >{{ v(snapshot.configured ? 'configured' : 'unset') }}</span
      >
    </div>
    <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">
      {{ v(snapshot.binding_error ? 'keyChanged' : snapshot.editable ? 'hint' : 'managed') }}
    </p>
    <form
      v-if="snapshot.editable && (editing || !snapshot.configured)"
      class="space-y-3"
      autocomplete="off"
      @submit.prevent="run('bind')"
    >
      <label class="block text-xs font-medium"
        >{{ v('hook') }}
        <input
          v-model.trim="webhook"
          autocomplete="new-password"
          type="password"
          spellcheck="false"
          required
          maxlength="512"
          placeholder="https://open.feishu.cn/open-apis/bot/v2/hook/…"
          class="input mt-1"
        />
      </label>
      <label class="block text-xs font-medium"
        >{{ v('secret') }}
        <input
          v-model.trim="secret"
          autocomplete="new-password"
          type="password"
          maxlength="256"
          :placeholder="v('optional')"
          class="input mt-1"
        />
      </label>
      <div class="flex gap-2">
        <button class="btn btn-primary btn-sm" type="submit" :disabled="busy || !webhook">
          {{ v('bind') }}
        </button>
        <button
          v-if="snapshot.configured"
          type="button"
          class="btn btn-secondary btn-sm"
          :disabled="busy"
          @click="reset"
        >
          {{ v('cancel') }}
        </button>
      </div>
    </form>
    <div v-else-if="snapshot.configured" class="flex flex-wrap gap-2">
      <button class="btn btn-secondary btn-sm" :disabled="busy" @click="run('test')">{{ v('test') }}</button>
      <template v-if="snapshot.editable">
        <button
          class="btn btn-secondary btn-sm"
          :disabled="busy"
          @click="edit"
        >
          {{ v('change') }}
        </button>
        <button class="btn btn-secondary btn-sm text-rose-600" :disabled="busy" @click="run('delete')">
          {{ v('remove') }}
        </button>
      </template>
    </div>
    <p
      v-if="message"
      :role="failed ? 'alert' : 'status'"
      class="text-xs leading-5"
      :class="failed ? 'text-rose-600 dark:text-rose-400' : 'text-emerald-700 dark:text-emerald-400'"
    >
      {{ v(message) }}
    </p>
  </section>
</template>

<script setup lang="ts">
import { ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { saveBot, deleteBot, testBot, type Alerts } from './api'
defineProps<{ snapshot: Alerts }>()
const emit = defineEmits<{ changed: [] }>()
const { t } = useI18n()
const v = (key: string) => t('traffic.feishu.' + key)
const editing = ref(false),
  busy = ref(false),
  failed = ref(false)
const message = ref(''),
  webhook = ref(''),
  secret = ref('')
function edit() {
  message.value = ''
  editing.value = true
}
function reset() {
  editing.value = false
  webhook.value = ''
  secret.value = ''
  message.value = ''
}
async function run(action: 'bind' | 'delete' | 'test') {
  if (busy.value) return
  if (action === 'test' && !window.confirm(v('confirmTest'))) return
  if (action === 'delete' && !window.confirm(v('confirmRemove'))) return
  busy.value = true
  failed.value = false
  message.value = ''
  try {
    if (action === 'test') {
      await testBot()
      message.value = 'testOk'
    } else {
      if (action === 'bind') await saveBot(webhook.value, secret.value)
      else await deleteBot()
      reset()
      message.value = action === 'bind' ? 'bound' : 'removed'
      emit('changed')
    }
  } catch {
    failed.value = true
    message.value = action === 'test' ? 'testError' : 'saveError'
  } finally {
    busy.value = false
  }
}
</script>
