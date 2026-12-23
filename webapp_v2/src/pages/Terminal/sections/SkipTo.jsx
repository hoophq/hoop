import classes from '../Terminal.module.css'

export default function SkipTo({ selector, children }) {
  return (
    <a
      href={selector}
      className={classes.skipLink}
      onClick={(e) => {
        e.preventDefault()
        document.querySelector(selector)?.focus()
      }}
    >
      {children}
    </a>
  )
}
