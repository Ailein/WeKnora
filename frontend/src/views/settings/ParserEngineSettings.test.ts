import assert from 'node:assert/strict'
import test from 'node:test'
import { fixture, flush } from '../../test-utils/vueFixture.ts'

test('MinerU keeps only the server response after save and binds the key to the edited endpoint', async t => {
  const original = 'https://mineru.example/service'
  const other = 'https://other.example/service'
  const checks: any[] = []
  const saves: any[] = []
  const { vm } = fixture(t).component(new URL('./ParserEngineSettings.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/stores/ui': { useUIStore: () => ({}) },
    '@/stores/auth': { useAuthStore: () => ({}) },
    'tdesign-vue-next': {},
    '@/api/model': { getWeKnoraCloudStatus: async () => ({}) },
    '@/api/system': {
      getParserEngines: async () => ({ connected: true, data: [] }),
      getParserEngineConfig: async () => ({ data: { mineru_endpoint: original, mineru_api_key: '***' } }),
      updateParserEngineConfig: async (config: any) => {
        saves.push(config)
        return { data: { ...config, mineru_server_api_key: '***' } }
      },
      checkParserEngines: async (config: any) => { checks.push(config); return { data: [] } },
    },
  })
  await flush()
  const open = () => vm.openDrawer({ Name: 'mineru' })
  open()
  vm.config.mineru_server_api_key = 'entered'
  await vm.onSave()
  assert.equal(saves[0].mineru_server_api_key, 'entered')
  open()
  assert.equal(vm.config.mineru_server_api_key, '***')
  vm.config.mineru_endpoint = original + '/'
  await vm.onCheck()
  assert.equal(checks[0].mineru_server_api_key, '***')
  vm.config.mineru_endpoint = other
  await vm.onCheck()
  assert.equal(checks[1].mineru_server_api_key, '')
  assert.equal(checks[1].mineru_api_key, '***')
  vm.config.mineru_server_api_key = 'replacement'
  await vm.onCheck()
  assert.equal(checks[2].mineru_server_api_key, 'replacement')
  vm.drawerVisible = false
  await flush()
  open()
  assert.equal(vm.config.mineru_endpoint, original)
  assert.equal(vm.config.mineru_server_api_key, '***')
})

// Fork: the DeepSeek OCR engine.
test('DeepSeek OCR settings are saved and the key stays with its base URL', async t => {
  const checks: any[] = []
  const saves: any[] = []
  const { vm } = fixture(t).component(new URL('./ParserEngineSettings.vue', import.meta.url), {
    'vue-i18n': { useI18n: () => ({ t: (key: string) => key }) },
    '@/stores/ui': { useUIStore: () => ({}) },
    '@/stores/auth': { useAuthStore: () => ({}) },
    'tdesign-vue-next': {},
    '@/api/model': { getWeKnoraCloudStatus: async () => ({}) },
    '@/api/system': {
      getParserEngines: async () => ({ connected: true, data: [] }),
      getParserEngineConfig: async () => ({ data: {} }),
      updateParserEngineConfig: async (config: any) => {
        saves.push(config)
        return { data: { ...config, deepseek_ocr_api_key: '***' } }
      },
      checkParserEngines: async (config: any) => { checks.push(config); return { data: [] } },
    },
  })
  await flush()
  const open = () => vm.openDrawer({ Name: 'deepseek_ocr' })
  open()
  vm.config.deepseek_ocr_api_key = 'entered'
  vm.config.deepseek_ocr_purpose = 'rich_layout_recognition'
  await vm.onSave()
  assert.equal(saves[0].deepseek_ocr_api_key, 'entered')
  assert.equal(saves[0].deepseek_ocr_base_url, '')
  assert.equal(saves[0].deepseek_ocr_purpose, 'rich_layout_recognition')
  open()
  assert.equal(vm.config.deepseek_ocr_api_key, '***')
  vm.config.deepseek_ocr_base_url = 'https://other.example'
  await vm.onCheck()
  assert.equal(checks[0].deepseek_ocr_api_key, '')
  vm.config.deepseek_ocr_api_key = 'replacement'
  await vm.onCheck()
  assert.equal(checks[1].deepseek_ocr_api_key, 'replacement')
  vm.config.deepseek_ocr_base_url = ''
  assert.equal(vm.config.deepseek_ocr_api_key, '***')
})
