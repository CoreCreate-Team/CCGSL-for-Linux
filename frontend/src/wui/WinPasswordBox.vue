<template>
  <div class="win-password-box" :style="rootStyle">
    <WinTextBox
      ref="textBoxRef"
      class="win-password-textbox"
      :Text="password"
      InputType="password"
      :IsPasswordVisible="isPasswordVisible"
      :Header="Header"
      :Description="Description"
      :PlaceholderText="PlaceholderText"
      :MaxLength="MaxLength"
      :IsEnabled="IsEnabled"
      :InputScope="InputScope"
      :SelectionHighlightColor="SelectionHighlightColor"
      :PreventKeyboardDisplayOnProgrammaticFocus="PreventKeyboardDisplayOnProgrammaticFocus"
      @update:Text="applyPassword"
      @GotFocus="emit('GotFocus')"
      @LostFocus="emit('LostFocus')"
      @Paste="onPaste">
      <template #actions>
        <button
          v-if="showRevealButton"
          class="win-textbox-action-button win-password-reveal"
          type="button"
          :disabled="!IsEnabled"
          :aria-label="t('text.reveal-password')"
          v-bind="{ 'tooltipservice.tooltip': t('text.reveal-password') }"
          @pointerdown.prevent="startPointerPeek"
          @pointerup.prevent="endPointerPeek"
          @pointercancel="endPointerPeek"
          @pointerleave="endPointerPeek"
          @keydown="startKeyPeek"
          @keyup="endKeyPeek"
          @blur="resetPeek">
          <span></span>
        </button>
      </template>
    </WinTextBox>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from 'vue';
import { useI18n } from './i18n/index';

const { t } = useI18n();
import type { CSSProperties } from 'vue';
import WinTextBox from './WinTextBox.vue';

type PasswordRevealMode = 'Peek' | 'Hidden' | 'Visible';

const props = withDefaults(defineProps<{
  Password?: string;
  Header?: string;
  HeaderTemplate?: unknown | null;
  Description?: string;
  PlaceholderText?: string;
  /** Retained for API compatibility. The browser chooses the native masking glyph. */
  PasswordChar?: string;
  PasswordRevealMode?: PasswordRevealMode;
  MaxLength?: number;
  IsEnabled?: boolean;
  CanPasteClipboardContent?: boolean;
  InputScope?: string;
  SelectionFlyout?: unknown | null;
  SelectionHighlightColor?: string;
  TextReadingOrder?: string;
  PreventKeyboardDisplayOnProgrammaticFocus?: boolean;
  Width?: number | string;
}>(), {
  Password: '',
  Header: '',
  HeaderTemplate: undefined,
  Description: '',
  PlaceholderText: '',
  PasswordRevealMode: 'Peek',
  MaxLength: 0,
  IsEnabled: true,
  CanPasteClipboardContent: true,
  InputScope: 'Password',
  SelectionFlyout: undefined,
  SelectionHighlightColor: '',
  TextReadingOrder: 'Default',
  PreventKeyboardDisplayOnProgrammaticFocus: false,
  Width: ''
});

const emit = defineEmits<{
  'update:Password': [value: string];
  PasswordChanging: [args: { IsContentChanging: boolean }];
  PasswordChanged: [];
  GotFocus: [];
  LostFocus: [];
}>();

const password = ref(props.Password);
const pointerPeeking = ref(false);
const keyPeeking = ref('');

const rootStyle = computed<CSSProperties>(() => ({
  width: props.Width === '' ? undefined : typeof props.Width === 'number' ? `${props.Width}px` : props.Width
}));
const showRevealButton = computed(() => props.PasswordRevealMode !== 'Hidden' && password.value.length > 0);
const isPasswordVisible = computed(() => props.PasswordRevealMode === 'Visible' ||
  (props.IsEnabled && props.PasswordRevealMode === 'Peek' && (pointerPeeking.value || !!keyPeeking.value)));

const applyPassword = (value: string) => {
  const next = props.MaxLength > 0 ? value.slice(0, props.MaxLength) : value;
  emit('PasswordChanging', { IsContentChanging: next !== password.value });
  password.value = next;
  emit('update:Password', next);
  emit('PasswordChanged');
};

const onPaste = (args: { Handled: boolean }) => {
  if (!props.CanPasteClipboardContent) {
    args.Handled = true;
  }
};

const startPointerPeek = (event: PointerEvent) => {
  if (event.button === 0 && props.PasswordRevealMode === 'Peek') pointerPeeking.value = true;
};

const endPointerPeek = () => {
  pointerPeeking.value = false;
};

const startKeyPeek = (event: KeyboardEvent) => {
  if (event.key !== 'Enter' && event.key !== ' ') return;
  event.preventDefault();
  event.stopPropagation();
  if (!event.repeat && props.PasswordRevealMode === 'Peek') keyPeeking.value = event.key;
};

const endKeyPeek = (event: KeyboardEvent) => {
  if (event.key !== 'Enter' && event.key !== ' ') return;
  event.preventDefault();
  event.stopPropagation();
  if (keyPeeking.value === event.key) keyPeeking.value = '';
};

const resetPeek = () => {
  pointerPeeking.value = false;
  keyPeeking.value = '';
};

onMounted(() => window.addEventListener('blur', resetPeek));
onBeforeUnmount(() => window.removeEventListener('blur', resetPeek));
watch([() => props.IsEnabled, () => props.PasswordRevealMode, showRevealButton], resetPeek);

watch(() => props.Password, (value) => {
  password.value = value ?? '';
});
</script>

<style scoped>
.win-password-box {
  display: inline-flex;
  min-width: 64px;
}

.win-password-textbox {
  width: 100%;
}

.win-password-reveal {
  display: grid;
  place-items: center;
}

.win-password-reveal span {
  font-size: 12px;
}
</style>
