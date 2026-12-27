import { useId, useRef, useState } from 'react'
import { matching, type Choice } from './accessOptions'
import css from './Admin.module.css'

export function AccessPicker({ label, placeholder, options, value, onChange, disabled }: {
  label: string; placeholder: string; options: Choice[]; value: string; onChange: (key: string) => void; disabled: boolean
}) {
  const id = useId()
  const field = useRef<HTMLInputElement>(null)
  const [query, setQuery] = useState('')
  const [open, setOpen] = useState(false)
  const [index, setIndex] = useState(0)
  const selected = options.find(o => o.key === value)
  const list = matching(options, query)
  const active = Math.min(index, list.length - 1)
  function close() {
    setOpen(false)
    setQuery('')
    setIndex(0)
  }
  function select(key: string) {
    onChange(key)
    close()
    field.current?.blur()
  }
  return <div className={css.picker}>
    <label htmlFor={id}>{label}</label>
    <div className={css.field}>
      <input id={id} role="combobox" autoComplete="off" disabled={disabled}
        aria-expanded={open} aria-controls={id + '-list'} aria-autocomplete="list"
        aria-activedescendant={open && active >= 0 ? id + '-' + active : undefined}
        placeholder={open ? 'Search…' : placeholder} title={selected?.detail}
        value={open ? query : selected?.label ?? ''}
        onFocus={() => setOpen(true)} onClick={() => setOpen(true)} onBlur={close}
        onChange={e => { setOpen(true); setQuery(e.target.value); setIndex(0); if (value) onChange('') }}
        onKeyDown={e => {
          if (e.key === 'Escape') { e.preventDefault(); field.current?.blur() }
          if (e.key === 'Enter') { e.preventDefault(); if (open && list[active]) select(list[active].key) }
          if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
            e.preventDefault()
            setOpen(true)
            const next = Math.max(0, Math.min(list.length - 1, active + (e.key === 'ArrowDown' ? 1 : -1)))
            setIndex(next)
            document.getElementById(id + '-' + next)?.scrollIntoView({ block: 'nearest' })
          }
        }} />
      {selected ? <button type="button" disabled={disabled} aria-label={'Clear ' + label}
        onMouseDown={e => e.preventDefault()} onClick={() => select('')}>×</button> : <span aria-hidden>⌄</span>}
    </div>
    {open && <div id={id + '-list'} role="listbox" aria-label={label} className={css.options}>
      {!list.length && <div>No matches</div>}
      {list.map((option, i) => <div key={option.key} role="option" id={id + '-' + i}
        aria-selected={option.key === value} data-active={i === active}
        onMouseDown={e => e.preventDefault()} onClick={() => select(option.key)}>
        {option.label}<small>{option.detail}</small>
      </div>)}
    </div>}
  </div>
}
