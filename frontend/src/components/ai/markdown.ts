// AI 对话气泡的轻量 Markdown 渲染器(对齐 Windows 桌面端 ui/MdRenderer.cpp 的视觉与语义)。
//
// 桌面端没有、但浏览器里必须有的两项:代码块右上角「复制」按钮;
// 只允许 http/https 链接生成 <a>(阻断 javascript: 注入)。
//
// 安全性:所有文本先 escapeHtml 再拼接标签,标签由本模块自己生成,
// 因此产物可以安全地交给 v-html(桌面端同理:富文本控件只承载 Run/Hyperlink)。

/** 转义文本节点与属性值(属性用引号包裹,所以引号也要转义)。 */
export function escapeHtml(s: string): string {
  return s
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

// 行内解析:与桌面端 kToken 正则一致(粗体/斜体/删除线/行内代码/链接)。
const INLINE_TOKEN = /(`[^`\n]+`|\*\*[^*\n]+\*\*|__[^_\n]+__|~~[^~\n]+~~|\[[^\]\n]+\]\([^)\n]+\)|\*[^*\s\n][^*\n]*\*)/g

/** 链接目标白名单:只放行 http/https,其余按纯文本处理。 */
function safeHref(url: string): string | null {
  const u = url.trim()
  if (/^https?:\/\//i.test(u)) return u
  return null
}

/** 渲染一行里的行内 Markdown。输入必须是已转义文本。 */
function renderInline(escaped: string): string {
  const out: string[] = []
  let pos = 0
  INLINE_TOKEN.lastIndex = 0
  for (let m = INLINE_TOKEN.exec(escaped); m; m = INLINE_TOKEN.exec(escaped)) {
    if (m.index > pos) out.push(escaped.slice(pos, m.index))
    const tok = m[0]
    if (tok.startsWith('**') && tok.endsWith('**') && tok.length >= 4) {
      out.push(`<strong>${tok.slice(2, -2)}</strong>`)
    } else if (tok.startsWith('__') && tok.endsWith('__') && tok.length >= 4) {
      out.push(`<strong>${tok.slice(2, -2)}</strong>`)
    } else if (tok.startsWith('~~') && tok.endsWith('~~') && tok.length >= 4) {
      // 桌面端把删除线简化成普通文本(见 renderInline 的注释),这里保持同一取舍。
      out.push(tok.slice(2, -2))
    } else if (tok.startsWith('`') && tok.endsWith('`') && tok.length >= 2) {
      out.push(`<code class="md-code-inline">${tok.slice(1, -1)}</code>`)
    } else if (tok.startsWith('*') && tok.endsWith('*') && tok.length >= 2) {
      out.push(`<em>${tok.slice(1, -1)}</em>`)
    } else if (tok.startsWith('[')) {
      const sp = tok.indexOf('](')
      const label = tok.slice(1, sp)
      const url = tok.slice(sp + 2, -1)
      const href = safeHref(url)
      if (href) {
        out.push(
          `<a class="md-link" href="${escapeHtml(href)}" target="_blank" rel="noopener noreferrer">${label}</a>`,
        )
      } else {
        out.push(`${label}(${url})`)
      }
    } else {
      out.push(tok)
    }
    pos = m.index + tok.length
  }
  if (pos < escaped.length) out.push(escaped.slice(pos))
  return out.join('')
}

/** 拆表格行 `| a | b |` 为单元格(与桌面端 appendTableBlock 同规则:去首尾空单元)。 */
function splitRow(line: string): string[] {
  const cells: string[] = []
  let cur = ''
  for (const ch of line) {
    if (ch === '|') {
      cells.push(cur)
      cur = ''
    } else {
      cur += ch
    }
  }
  cells.push(cur)
  if (cells.length && cells[0].trim() === '') cells.shift()
  if (cells.length && cells[cells.length - 1].trim() === '') cells.pop()
  return cells
}

const RE_FENCE = /^\s*```(.*)$/
const RE_HEADING = /^\s*(#{1,6})\s+(.*)$/
const RE_BULLET = /^\s*[-*+]\s+(.*)$/
const RE_ORDERED = /^\s*\d+[.)]\s+(.*)$/
const RE_QUOTE = /^\s*&gt;\s?(.*)$/
const RE_TABLE_SEP = /^\s*\|[\s:\-|]+\|\s*$/
const RE_TABLE_ROW = /^\s*\|.*\|\s*$/

/** 代码块的复制按钮文案与语言标签由调用方通过 data 属性读取,避免在这里持有状态。 */
export function renderMarkdown(text: string): string {
  const lines = escapeHtml(text ?? '').split('\n')
  const out: string[] = []
  let codeBuf: string[] = []
  let codeLang = ''
  let inCode = false
  let inUl = false
  let inOl = false
  let tableBuf: string[] = []

  const closeLists = () => {
    if (inUl) {
      out.push('</ul>')
      inUl = false
    }
    if (inOl) {
      out.push('</ol>')
      inOl = false
    }
  }
  const flushTable = () => {
    if (!tableBuf.length) return
    const rows = tableBuf.filter((r) => !RE_TABLE_SEP.test(r)).map(splitRow)
    tableBuf = []
    if (!rows.length) return
    const cols = rows.reduce((n, r) => Math.max(n, r.length), 0)
    const head = rows[0] ?? []
    const body = rows.slice(1)
    const cellsHtml = (cells: string[], header: boolean) => {
      let s = ''
      for (let c = 0; c < cols; c += 1) {
        const raw = c < cells.length ? cells[c].trim() : ''
        const inner = renderInline(raw)
        s += header
          ? `<th class="md-th">${inner}</th>`
          : `<td class="md-td">${inner}</td>`
      }
      return s
    }
    let html = '<div class="md-table-frame"><table class="md-table"><thead><tr>'
    html += cellsHtml(head, true)
    html += '</tr></thead>'
    if (body.length) {
      html += '<tbody>'
      for (const r of body) html += `<tr>${cellsHtml(r, false)}</tr>`
      html += '</tbody>'
    }
    html += '</table></div>'
    out.push(html)
  }
  const flushCode = () => {
    if (!codeBuf.length && !inCode) return
    const code = codeBuf.join('\n')
    codeBuf = []
    const lang = codeLang
    codeLang = ''
    out.push(
      '<div class="md-codeblock">' +
        '<div class="md-codeblock-head">' +
        `<span class="md-codeblock-lang">${lang || 'text'}</span>` +
        '<button type="button" class="md-copy" data-md-copy>复制</button>' +
        '</div>' +
        `<pre class="md-pre"><code>${code}</code></pre>` +
        '</div>',
    )
  }

  for (const raw of lines) {
    const fence = raw.match(RE_FENCE)
    if (fence) {
      if (inCode) {
        flushCode()
        inCode = false
      } else {
        closeLists()
        flushTable()
        inCode = true
        codeLang = fence[1].trim()
      }
      continue
    }
    if (inCode) {
      codeBuf.push(raw)
      continue
    }
    if (RE_TABLE_ROW.test(raw)) {
      closeLists()
      tableBuf.push(raw)
      continue
    }
    flushTable()

    const heading = raw.match(RE_HEADING)
    if (heading) {
      closeLists()
      const level = Math.min(heading[1].length, 6)
      out.push(`<h${level} class="md-h">${renderInline(heading[2])}</h${level}>`)
      continue
    }
    const bullet = raw.match(RE_BULLET)
    if (bullet) {
      if (inOl) {
        out.push('</ol>')
        inOl = false
      }
      if (!inUl) {
        out.push('<ul class="md-ul">')
        inUl = true
      }
      out.push(`<li>${renderInline(bullet[1])}</li>`)
      continue
    }
    const ordered = raw.match(RE_ORDERED)
    if (ordered) {
      if (inUl) {
        out.push('</ul>')
        inUl = false
      }
      if (!inOl) {
        out.push('<ol class="md-ol">')
        inOl = true
      }
      out.push(`<li>${renderInline(ordered[1])}</li>`)
      continue
    }
    closeLists()
    const quote = raw.match(RE_QUOTE)
    if (quote) {
      out.push(`<blockquote class="md-quote">${renderInline(quote[1])}</blockquote>`)
      continue
    }
    if (raw.trim() === '') continue
    out.push(`<p class="md-p">${renderInline(raw)}</p>`)
  }
  if (inCode) flushCode()
  closeLists()
  flushTable()
  return out.join('')
}

/** 纯文本摘要(aria-label / 复制兜底用):去掉 Markdown 标记。 */
export function markdownToPlain(md: string): string {
  return (md ?? '')
    .replace(/```[\s\S]*?```/g, (m) => m.replace(/```[^\n]*\n?/g, ''))
    .replace(/`([^`]*)`/g, '$1')
    .replace(/\*\*([^*]*)\*\*/g, '$1')
    .replace(/\*([^*]*)\*/g, '$1')
    .replace(/~~([^~]*)~~/g, '$1')
    .replace(/\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/^\s*#{1,6}\s+/gm, '')
}
