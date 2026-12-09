import assert from 'node:assert/strict'
import test from 'node:test'

import {
  browserConfigFromForm,
  browserFormFromConfig,
  defaultBrowserForm,
  parseBrowserAllowFrom,
  validateBrowserForm,
} from './imBrowser.ts'

test('parses the sender allowlist with mixed separators and dedupes', () => {
  assert.deepEqual(parseBrowserAllowFrom('+60 12-345 6789，123456789\n 123456789 ; '), [
    '+60 12-345 6789',
    '123456789',
  ])
})

test('round-trips a stored config through the form', () => {
  const form = browserFormFromConfig({ enabled: true, allow_from: ['60123', '42'], owner_user_id: 'u1' })
  assert.deepEqual(form, { enabled: true, allowFromText: '60123\n42' })
  assert.deepEqual(browserConfigFromForm(form), { enabled: true, allow_from: ['60123', '42'] })
  assert.deepEqual(browserFormFromConfig(undefined), defaultBrowserForm())
})

test('validates only an enabled form', () => {
  assert.equal(validateBrowserForm({ enabled: false, allowFromText: '' }, 'slack'), '')
  assert.equal(validateBrowserForm({ enabled: true, allowFromText: '42' }, 'slack'), 'agentEditor.im.browser.unsupported')
  assert.equal(validateBrowserForm({ enabled: true, allowFromText: ' ' }, 'telegram'), 'agentEditor.im.browser.allowFromRequired')
  assert.equal(validateBrowserForm({ enabled: true, allowFromText: '*' }, 'whatsapp'), 'agentEditor.im.browser.noWildcard')
  assert.equal(validateBrowserForm({ enabled: true, allowFromText: '42' }, 'telegram'), '')
})
