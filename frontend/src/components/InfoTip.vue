<script setup>
import { HelpCircleOutline } from '@vicons/ionicons5'

defineProps({
  text: { type: String, default: '' },
  placement: { type: String, default: 'top' },
  maxWidth: { type: String, default: '270px' }
})
</script>

<template>
  <n-tooltip trigger="hover" :placement="placement" :style="{ maxWidth }">
    <template #trigger>
      <span
        class="am-info-tip"
        role="button"
        tabindex="0"
        :aria-label="text || '说明'"
        @click.stop
      >
        <n-icon size="16"><HelpCircleOutline /></n-icon>
      </span>
    </template>
    <slot>{{ text }}</slot>
  </n-tooltip>
</template>

<style scoped>
.am-info-tip {
  display: inline-flex;
  align-items: center;
  justify-content: center;
  vertical-align: middle;
  margin-left: 2px;
  color: var(--am-text-tertiary);
  cursor: help;
  transition: color 0.15s ease;
  flex-shrink: 0;
}
.am-info-tip:hover,
.am-info-tip:focus-visible {
  color: var(--am-text-secondary);
  outline: none;
}
</style>
