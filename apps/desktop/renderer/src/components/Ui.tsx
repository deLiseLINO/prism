import { cloneElement, Component, Fragment, isValidElement, useEffect, useId, useRef, type ReactElement, type ReactNode } from 'react'
import { createPortal } from 'react-dom'
import { ReportActions } from './ReportActions'

export interface CardProps {
  readonly title?: string
  readonly tone?: 'default' | 'warn' | 'error' | 'ok'
  readonly action?: ReactNode
  readonly children: ReactNode
}

export function Card({ title, tone = 'default', action, children }: CardProps): JSX.Element {
  const toneClass = tone === 'default' ? '' : `card--${tone}`
  return (
    <section className={`card ${toneClass}`.trim()}>
      {title !== undefined || action !== undefined ? (
        <div className="card__head">
          <div className="card__headings">
            {title !== undefined ? <h3 className="card__title">{title}</h3> : null}
          </div>
          {action !== undefined ? <div className="card__action">{action}</div> : null}
        </div>
      ) : null}
      <div className="card__body">{children}</div>
    </section>
  )
}

export interface StateProps<T> {
  readonly state:
    | { readonly kind: 'idle' }
    | { readonly kind: 'loading' }
    | { readonly kind: 'ready'; readonly value: T; readonly stale?: Error }
    | { readonly kind: 'error'; readonly error: Error }
  readonly children: (value: T) => ReactNode
  readonly loadingLabel?: string
  readonly empty?: ReactNode
  readonly onRetry?: () => void
}

export function AsyncBoundary<T>({
  state,
  children,
  loadingLabel,
  empty,
  onRetry,
}: StateProps<T>): JSX.Element {
  switch (state.kind) {
    case 'idle':
    case 'loading':
      return (
        <div className="state state--loading" role="status" aria-busy="true">
          <span className="sr-only">{loadingLabel ?? 'Loading…'}</span>
          <SkeletonRows rows={3} />
        </div>
      )
    case 'error':
      return (
        <div className="state state--error" role="alert">
          <p className="state__headline">Couldn’t load this section</p>
          <p className="state__detail">{state.error.message}</p>
          {onRetry !== undefined ? (
            <div className="state__retry">
              <Button tone="ghost" size="sm" onClick={onRetry}>
                Retry
              </Button>
            </div>
          ) : null}
        </div>
      )
    case 'ready': {
      const node = children(state.value)
      if (empty !== undefined && isEmpty(node)) {
        return <div className="state state--empty">{empty}</div>
      }
      return <>{node}</>
    }
  }
}

function isEmpty(node: ReactNode): boolean {
  if (node === null || node === undefined || node === false) return true
  if (Array.isArray(node)) return node.length === 0
  return false
}

export interface BannerProps {
  readonly tone: 'info' | 'warn' | 'error' | 'ok'
  readonly title: string
  readonly children?: ReactNode
  readonly action?: ReactNode
}

export function Banner({ tone, title, action, children }: BannerProps): JSX.Element {
  return (
    <div className={`banner banner--${tone}`} role={tone === 'error' ? 'alert' : 'status'}>
      <div className="banner__body">
        <p className="banner__title">{title}</p>
        {children !== undefined ? <p className="banner__detail">{children}</p> : null}
      </div>
      {action !== undefined ? <div className="banner__action">{action}</div> : null}
    </div>
  )
}

/* Placed once per screen, above data that failed to reload. The data stays
   visible and useAsync keeps retrying, so the notice leaves by itself. */
export function StaleNotice({ state }: { readonly state: StateProps<unknown>['state'] }): JSX.Element | null {
  if (state.kind !== 'ready' || state.stale === undefined) return null
  return (
    <Banner tone="warn" title="Showing the last loaded data. Reconnecting…">
      {state.stale.message}
    </Banner>
  )
}

export interface ButtonProps {
  readonly children: ReactNode
  readonly onClick: () => void
  readonly disabled?: boolean
  readonly tone?: 'primary' | 'ghost' | 'danger' | 'warn'
  readonly size?: 'lg' | 'md' | 'sm'
  readonly type?: 'button' | 'submit'
  readonly busy?: boolean
  readonly title?: string
  readonly autoFocus?: boolean
}

export function Button({
  children,
  onClick,
  disabled,
  tone = 'primary',
  size = 'md',
  type = 'button',
  busy,
  title,
  autoFocus,
}: ButtonProps): JSX.Element {
  return (
    <button
      type={type}
      className={size === 'md' ? `btn btn--${tone}` : `btn btn--${tone} btn--${size}`}
      onClick={onClick}
      disabled={disabled === true || busy === true}
      aria-busy={busy === true}
      title={title}
      autoFocus={autoFocus === true}
    >
      {busy === true ? <span className="btn__spinner" aria-hidden="true" /> : null}
      <span>{children}</span>
    </button>
  )
}

export interface ToggleProps {
  readonly checked: boolean
  readonly onChange: (next: boolean) => void
  readonly label: string
  readonly disabled?: boolean
  readonly visuallyHidden?: boolean
}

export function Toggle({ checked, onChange, label, disabled, visuallyHidden }: ToggleProps): JSX.Element {
  return (
    <label className={`toggle ${disabled === true ? 'toggle--disabled' : ''} ${visuallyHidden === true ? 'toggle--icon-only' : ''}`.trim()}>
      <input
        type="checkbox"
        checked={checked}
        disabled={disabled === true}
        onChange={(event) => onChange(event.target.checked)}
      />
      <span className="toggle__track" aria-hidden="true">
        <span className="toggle__thumb" />
      </span>
      <span className={visuallyHidden === true ? 'sr-only' : 'toggle__label'}>{label}</span>
    </label>
  )
}

export interface FieldProps {
  readonly label: string
  readonly hint?: string
  readonly htmlFor: string
  readonly children: ReactNode
}

export function Field({ label, hint, htmlFor, children }: FieldProps): JSX.Element {
  const hintId = `${htmlFor}-hint`
  const linked =
    hint !== undefined && isValidElement(children)
      ? cloneElement(children as ReactElement<Record<string, unknown>>, { 'aria-describedby': hintId })
      : children
  return (
    <div className="field">
      <label className="field__label" htmlFor={htmlFor}>
        {label}
      </label>
      {linked}
      {hint !== undefined ? <p className="field__hint" id={hintId}>{hint}</p> : null}
    </div>
  )
}

export interface TextInputProps {
  readonly id: string
  readonly value: string
  readonly onChange: (next: string) => void
  readonly placeholder?: string
  readonly type?: 'text' | 'password' | 'number'
  readonly autoComplete?: string
  readonly disabled?: boolean
  readonly min?: number
  readonly max?: number
  readonly step?: number
  readonly spellCheck?: boolean
  readonly ariaLabel?: string
}

export function TextInput({
  id,
  value,
  onChange,
  placeholder,
  type = 'text',
  autoComplete,
  disabled,
  min,
  max,
  step,
  spellCheck,
  ariaLabel,
}: TextInputProps): JSX.Element {
  return (
    <input
      id={id}
      type={type}
      className="text-input"
      value={value}
      placeholder={placeholder}
      autoComplete={autoComplete}
      disabled={disabled === true}
      min={min}
      max={max}
      step={step}
      spellCheck={spellCheck}
      aria-label={ariaLabel}
      onChange={(event) => onChange(event.target.value)}
    />
  )
}

export interface SelectProps<T extends string> {
  readonly id: string
  readonly value: T
  readonly onChange: (next: T) => void
  readonly options: readonly { readonly value: T; readonly label: string }[]
  readonly disabled?: boolean
}

export function Select<T extends string>({ id, value, onChange, options, disabled }: SelectProps<T>): JSX.Element {
  return (
    <select
      id={id}
      className="select"
      value={value}
      disabled={disabled === true}
      onChange={(event) => onChange(event.target.value as T)}
    >
      {options.map((option) => (
        <option key={option.value} value={option.value}>
          {option.label}
        </option>
      ))}
    </select>
  )
}

export interface RowProps {
  readonly children: ReactNode
  readonly align?: 'start' | 'end' | 'center'
  readonly gap?: 'tight' | 'normal' | 'loose'
}

export function Row({ children, align = 'start', gap = 'normal' }: RowProps): JSX.Element {
  return (
    <div className={`row row--${align} row--${gap}`}>{children}</div>
  )
}

export interface StackProps {
  readonly children: ReactNode
  readonly gap?: 'tight' | 'normal' | 'loose'
}

export function Stack({ children, gap = 'normal' }: StackProps): JSX.Element {
  return <div className={`stack stack--${gap}`}>{children}</div>
}

export interface SearchInputProps {
  readonly id: string
  readonly value: string
  readonly onChange: (next: string) => void
  readonly placeholder?: string
  readonly ariaLabel?: string
  readonly hotkey?: boolean
}

export function SearchInput({ id, value, onChange, placeholder, ariaLabel, hotkey = false }: SearchInputProps): JSX.Element {
  const inputRef = useRef<HTMLInputElement>(null)

  useEffect(() => {
    if (!hotkey) return
    const onKey = (event: globalThis.KeyboardEvent): void => {
      if (event.code !== 'Slash' || event.metaKey || event.ctrlKey || event.altKey) return
      const target = event.target as HTMLElement | null
      if (target !== null && (target.tagName === 'INPUT' || target.tagName === 'TEXTAREA' || target.isContentEditable)) return
      const input = inputRef.current
      if (input === null) return
      event.preventDefault()
      input.focus()
      input.select()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [hotkey])

  return (
    <div className="search search--grow">
      <svg className="search__icon" viewBox="0 0 20 20" fill="none" stroke="currentColor" strokeWidth="1.6" strokeLinecap="round" aria-hidden="true">
        <circle cx="9" cy="9" r="5.5" />
        <path d="m13.2 13.2 3.3 3.3" />
      </svg>
      <input
        id={id}
        ref={inputRef}
        type="search"
        className="text-input search__input"
        value={value}
        placeholder={placeholder}
        aria-label={ariaLabel ?? placeholder ?? 'Search'}
        autoComplete="off"
        spellCheck={false}
        onChange={(event) => onChange(event.target.value)}
      />
      {hotkey ? <kbd className="search__kbd" aria-hidden="true">/</kbd> : null}
    </div>
  )
}

export interface StatProps {
  readonly label: string
  readonly value: string
  readonly tone?: 'default' | 'ok' | 'warn' | 'error'
  readonly hint?: string
}

export function Stat({ label, value, tone = 'default', hint }: StatProps): JSX.Element {
  return (
    <div className={`stat stat--${tone}`}>
      <p className="stat__label">{label}</p>
      <p className="stat__value">{value}</p>
      {hint !== undefined ? <p className="stat__hint">{hint}</p> : null}
    </div>
  )
}

export interface EmptyProps {
  readonly title: string
  readonly children?: ReactNode
  readonly action?: ReactNode
  readonly icon?: string
  readonly inline?: boolean
}

export function Empty({ title, children, action, icon, inline = false }: EmptyProps): JSX.Element {
  return (
    <div className={inline ? 'empty empty--inline' : 'empty'}>
      {icon !== undefined ? (
        <span className="empty__icon" aria-hidden="true">
          <svg width="20" height="20"><use href={icon} /></svg>
        </span>
      ) : null}
      <p className="empty__title">{title}</p>
      {children !== undefined ? <div className="empty__body">{children}</div> : null}
      {action !== undefined ? <div className="empty__action">{action}</div> : null}
    </div>
  )
}

export interface ConfirmDetail {
  readonly label: string
  readonly value: string
}

export function SkeletonRows({ rows = 3 }: { readonly rows?: number }): JSX.Element {
  return (
    <div className="skel-rows" aria-hidden="true">
      {Array.from({ length: rows }, (_, index) => (
        <div className="skel-row" key={index}>
          <span className="skel skel-dot" />
          <span className="skel skel-bar" style={{ width: `${46 - index * 8}%` }} />
        </div>
      ))}
    </div>
  )
}

export interface ConfirmProps {
  readonly title: string
  readonly detail: string
  readonly confirmLabel: string
  readonly onConfirm: () => void
  readonly onCancel: () => void
  readonly busy?: boolean
  readonly tone?: 'danger' | 'warn'
  readonly note?: string
  readonly details?: readonly ConfirmDetail[]
}

export function Confirm({
  title,
  detail,
  confirmLabel,
  onConfirm,
  onCancel,
  busy,
  tone = 'danger',
  note,
  details,
}: ConfirmProps): JSX.Element {
  const detailId = useId()
  useEffect(() => {
    const onKey = (event: KeyboardEvent): void => {
      if (event.key === 'Escape') onCancel()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onCancel])
  return (
    <div
      className={tone === 'warn' ? 'confirm confirm--warn' : 'confirm'}
      role="alertdialog"
      aria-modal="false"
      aria-label={title}
      aria-describedby={detailId}
    >
      <p className="confirm__title">{title}</p>
      <p className="confirm__detail" id={detailId}>{detail}</p>
      {note !== undefined ? <p className="confirm__note">{note}</p> : null}
      {details !== undefined ? <DetailsList rows={details} /> : null}
      <div className="confirm__actions">
        <Button tone="ghost" size="sm" autoFocus onClick={onCancel} disabled={busy === true}>
          Cancel
        </Button>
        <Button tone={tone} size="sm" onClick={onConfirm} busy={busy === true}>
          {confirmLabel}
        </Button>
      </div>
    </div>
  )
}

export function DetailsList({ rows }: { readonly rows: readonly ConfirmDetail[] }): JSX.Element {
  return (
    <details className="more">
      <summary>Details</summary>
      <dl>
        {rows.map((row) => (
          <Fragment key={row.label}>
            <dt>{row.label}</dt>
            <dd>{row.value}</dd>
          </Fragment>
        ))}
      </dl>
    </details>
  )
}
export function isErrorShape(value: unknown): value is { readonly message?: unknown } {
  return typeof value === 'object' && value !== null && 'message' in value
}

export function describeUnknownError(error: unknown): string {
  if (isErrorShape(error) && typeof error.message === 'string' && error.message !== '') {
    return error.message
  }
  return String(error)
}

export function ErrorToast({
  title,
  detail,
  onClose,
}: {
  readonly title: string
  readonly detail: string
  readonly onClose: () => void
}): JSX.Element {
  useEffect(() => {
    const onKey = (event: globalThis.KeyboardEvent): void => {
      if (event.key === 'Escape') onClose()
    }
    window.addEventListener('keydown', onKey)
    return () => window.removeEventListener('keydown', onKey)
  }, [onClose])
  return createPortal(
    <section className="error-toast card" role="alert" aria-label={title}>
      <header className="error-toast__head">
        <div className="msm-title">{title}</div>
        <button type="button" className="ibtn" aria-label="Close" onClick={onClose}>
          <svg width="13" height="13" viewBox="0 0 14 14" fill="none" stroke="currentColor" strokeWidth="1.2" strokeLinecap="round"><path d="M2.5 2.5l9 9M11.5 2.5l-9 9" /></svg>
        </button>
      </header>
      <p className="note">{detail}</p>
      <div className="error-toast__actions">
        <ReportActions title={title} detail={detail} />
      </div>
    </section>,
    document.body,
  )
}

export class RenderErrorBoundary extends Component<
  { readonly children: ReactNode },
  { readonly error: unknown | null }
> {
  override state: { readonly error: unknown | null } = { error: null }

  static getDerivedStateFromError(error: unknown): { readonly error: unknown } {
    return { error }
  }

  override render(): ReactNode {
    const { error } = this.state
    if (error !== null) {
      return (
        <ErrorToast
          title="Something went wrong"
          detail={describeUnknownError(error)}
          onClose={() => this.setState({ error: null })}
        />
      )
    }
    return this.props.children
  }
}
