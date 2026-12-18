import '@fontsource-variable/inter'
import '@fontsource-variable/noto-sans-sc'

export const APP_FONT_FAMILY =
  '"Inter Variable", "Noto Sans SC Variable", -apple-system, BlinkMacSystemFont, "SF Pro Text", "PingFang SC", "Microsoft YaHei UI", sans-serif'

if (typeof document !== 'undefined') {
  document.documentElement.style.setProperty('--am-font-sans', APP_FONT_FAMILY)
}
