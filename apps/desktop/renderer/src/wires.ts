// Cline is switched off: no new sign-ins and no new Cline providers. Existing ones keep working.
// The daemon has its own switch, clineLoginEnabled.
export const CLINE_ENABLED: boolean = false

export const WIRE_OPTIONS: readonly { readonly value: string; readonly label: string }[] = [
  { value: 'chat', label: 'openai-completions' },
  { value: 'responses', label: 'openai-responses' },
  { value: 'messages', label: 'anthropic' },
  { value: 'google', label: 'google' },
  { value: 'cline', label: 'cline' },
]

// Wires a provider can be created with or switched to.
export const WIRE_CHOICES = WIRE_OPTIONS.filter((option) => CLINE_ENABLED || option.value !== 'cline')

export function wireLabel(value: string): string {
  return WIRE_OPTIONS.find((option) => option.value === value)?.label ?? value
}

export type OverrideWire = 'responses' | 'chat' | 'messages' | 'google'

export const OVERRIDE_WIRES: readonly { readonly value: OverrideWire; readonly label: string }[] = WIRE_OPTIONS.filter(
  (option): option is { readonly value: OverrideWire; readonly label: string } => option.value !== 'cline',
)

export function isOverridableWire(value: string): boolean {
  return OVERRIDE_WIRES.some((wire) => wire.value === value)
}
