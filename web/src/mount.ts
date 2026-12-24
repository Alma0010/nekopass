import { createApp, h, type Component } from 'vue'
import {ElConfigProvider} from 'element-plus'
import zhCn from 'element-plus/es/locale/lang/zh-cn'
import {
  ElAlert,
  ElAutocomplete,
  ElButton,
  ElCheckbox,
  ElCollapse,
  ElCollapseItem,
  ElDatePicker,
  ElDescriptions,
  ElDescriptionsItem,
  ElDialog,
  ElDropdown,
  ElDropdownItem,
  ElDropdownMenu,
  ElEmpty,
  ElForm,
  ElFormItem,
  ElInput,
  ElInputNumber,
  ElLoading,
  ElOption,
  ElOptionGroup,
  ElPagination,
  ElPopover,
  ElRadio,
  ElRadioButton,
  ElRadioGroup,
  ElSelect,
  ElSkeleton,
  ElSkeletonItem,
  ElSpace,
  ElSwitch,
  ElTabPane,
  ElTable,
  ElTableColumn,
  ElTabs,
  ElTag,
  ElTooltip
} from 'element-plus'
import 'element-plus/dist/index.css'
import 'element-plus/theme-chalk/dark/css-vars.css'
import './style.css'
import {loadSite} from './site'
import NavigationRoot from './NavigationRoot.vue'
import {resolveRoute} from './navigation'
import {applyTheme} from './theme'
export {applyTheme} from './theme'

export function mount(component: Component, props: Record<string, unknown> = {}) {
 document.documentElement.dataset.density = localStorage.getItem('nekopass-density') || 'normal'
 applyTheme(localStorage.getItem('nekopass-theme-v3') !== 'light')
 window.addEventListener('pageshow', e => { if (e.persisted) location.reload() })
 const routed = !!resolveRoute(location.pathname)
 const app = createApp({
  render: () => h(ElConfigProvider, {locale:zhCn}, {
   default: () => routed ? h(NavigationRoot, {initial:component, initialProps:props}) : h(component, props)
  })
 })
 // Load module switches before page components can request their data.
 const components = [
  ElAlert, ElAutocomplete, ElButton, ElCheckbox, ElCollapse, ElCollapseItem, ElDatePicker, ElDescriptions, ElDescriptionsItem, ElDialog, ElDropdown, ElDropdownItem, ElDropdownMenu, ElEmpty, ElForm, ElFormItem, ElInput, ElInputNumber, ElLoading, ElOption, ElOptionGroup, ElPagination, ElPopover, ElRadio, ElRadioButton, ElRadioGroup, ElSelect, ElSkeleton, ElSkeletonItem, ElSpace, ElSwitch, ElTabPane, ElTable, ElTableColumn, ElTabs, ElTag, ElTooltip
 ]
 for (const component of components) app.use(component)
 void loadSite().then(() => app.mount('#app'))
}
