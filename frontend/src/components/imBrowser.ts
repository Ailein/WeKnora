import type { IMBrowserConfig } from '@/api/agent/index'

/** 渠道「本机浏览器」设置的表单字段（白名单在文本框里逗号或换行分隔）。 */
export interface BrowserForm {
  enabled: boolean
  allowFromText: string
}

/** 支持本机浏览器的渠道：发送人有稳定 ID 可以对白名单。 */
export const BROWSER_PLATFORMS = new Set(['whatsapp', 'telegram'])

const MAX_SENDERS = 50

export function defaultBrowserForm(): BrowserForm {
  return { enabled: false, allowFromText: '' }
}

/** 拆分白名单：中英文逗号、分号、换行分隔，去空白和重复，最多 50 个。 */
export function parseBrowserAllowFrom(text: string): string[] {
  const seen = new Set<string>()
  const out: string[] = []
  for (const part of text.split(/[,，;；\n]/)) {
    const id = part.trim()
    if (!id || seen.has(id)) continue
    seen.add(id)
    out.push(id)
  }
  return out.slice(0, MAX_SENDERS)
}

export function browserFormFromConfig(cfg?: IMBrowserConfig | null): BrowserForm {
  return {
    enabled: !!cfg?.enabled,
    allowFromText: (cfg?.allow_from || []).join('\n'),
  }
}

/** 表单转成接口字段；服务端会规范号码格式，并把浏览器绑定到打开此项的成员。 */
export function browserConfigFromForm(form: BrowserForm): IMBrowserConfig {
  return { enabled: form.enabled, allow_from: parseBrowserAllowFrom(form.allowFromText) }
}

/** 返回 i18n key；没有问题时返回空字符串。 */
export function validateBrowserForm(form: BrowserForm, platform: string): string {
  if (!form.enabled) return ''
  if (!BROWSER_PLATFORMS.has(platform)) return 'agentEditor.im.browser.unsupported'
  const ids = parseBrowserAllowFrom(form.allowFromText)
  if (ids.length === 0) return 'agentEditor.im.browser.allowFromRequired'
  if (ids.includes('*')) return 'agentEditor.im.browser.noWildcard'
  return ''
}
