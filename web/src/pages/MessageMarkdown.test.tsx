import { renderToStaticMarkup } from 'react-dom/server'
import { describe, expect, it } from 'vitest'
import { MessageMarkdown } from './MessageMarkdown'

function render(text: string) {
  return renderToStaticMarkup(<MessageMarkdown>{text}</MessageMarkdown>)
}

describe('MessageMarkdown', () => {
  it('renders headings, links, inline code, and fenced code', () => {
    const html = render('# Heading\n\n[Docs](https://example.com) and `api`\n\n```html\n<div>example</div>\n```')
    expect(html).toContain('<h1>Heading</h1>')
    expect(html).toContain('<a href="https://example.com">Docs</a>')
    expect(html).toContain('<code>api</code>')
    expect(html).toContain('<pre><code class="language-html">&lt;div&gt;example&lt;/div&gt;')
  })

  it('renders GFM tables, read-only tasks, and strikethrough', () => {
    const html = render('| Name | Status |\n| --- | --- |\n| Chat | Done |\n\n- [x] Done\n\n~~old~~')
    expect(html).toContain('<table>')
    expect(html).toContain('<td>Chat</td>')
    expect(html).toMatch(/<input [^>]*disabled=""[^>]*\/>/)
    expect(html).toContain('<del>old</del>')
  })

  it('does not render raw HTML, fetch embedded images, or allow unsafe link schemes', () => {
    const html = render('<b>text</b>\n\n![remote](https://example.com/image.png)\n\n[unsafe](javascript:example)')
    expect(html).toContain('text')
    expect(html).not.toContain('<b>')
    expect(html).not.toContain('<img')
    expect(html).not.toContain('https://example.com/image.png')
    expect(html).not.toContain('javascript:')
  })
})
