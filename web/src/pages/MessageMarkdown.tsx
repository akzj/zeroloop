import { memo } from 'react'
import Markdown, { type Components } from 'react-markdown'
import remarkGfm from 'remark-gfm'
import styles from './MessageMarkdown.module.css'

const plugins = [remarkGfm]
const components: Components = {
  table: ({ children }) => (
    <div className={styles.tableScroll}><table>{children}</table></div>
  ),
}

export const MessageMarkdown = memo(function MessageMarkdown({ children, preserveLineBreaks = false }: {
  children: string
  preserveLineBreaks?: boolean
}) {
  return (
    <div className={preserveLineBreaks ? `${styles.markdown} ${styles.preserveLineBreaks}` : styles.markdown}>
      <Markdown remarkPlugins={plugins} components={components} skipHtml disallowedElements={['img']}>
        {children}
      </Markdown>
    </div>
  )
})
