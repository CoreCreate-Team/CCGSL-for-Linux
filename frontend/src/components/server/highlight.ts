// highlight.ts — 编辑配置文件(ServerFilesPageHighlight 轻量版)的着色规则与实现。

type HlRule = { re: string; cls: string }

export const HL_RULES: Record<string, HlRule[]> = {
  json: [
    { re: '\\/\\/[^\\n]*|\\/\\*[\\s\\S]*?\\*\\/', cls: 'comment' },
    { re: '"(?:\\\\.|[^"\\\\])*"(?=\\s*:)', cls: 'key' },
    { re: '"(?:\\\\.|[^"\\\\])*"', cls: 'str' },
    { re: '-?\\b\\d+(?:\\.\\d+)?(?:[eE][+-]?\\d+)?\\b', cls: 'num' },
    { re: '\\b(?:true|false|null)\\b', cls: 'kw' },
  ],
  yaml: [
    { re: '#[^\\n]*', cls: 'comment' },
    { re: '^[ \\t]*[\\w.\\-]+(?=\\s*:)', cls: 'key' },
    { re: '"(?:\\\\.|[^"\\\\])*"|\'(?:[^\']|\'\')*\'', cls: 'str' },
    { re: '\\b\\d+(?:\\.\\d+)?\\b', cls: 'num' },
    { re: '\\b(?:true|false|null|yes|no|on|off)\\b', cls: 'kw' },
  ],
  xml: [
    { re: '<!--[\\s\\S]*?-->', cls: 'comment' },
    { re: '</?[\\w:.-]+', cls: 'tag' },
    { re: '/?>', cls: 'tag' },
    { re: '[\\w:.-]+(?=\\s*=)', cls: 'key' },
    { re: '"[^"]*"|\'[^\']*\'', cls: 'str' },
  ],
  ini: [
    { re: '^[ \\t]*[#;][^\\n]*', cls: 'comment' },
    { re: '^[ \\t]*\\[[^\\]\\n]*\\]', cls: 'tag' },
    { re: '^[ \\t]*[^=:#\\s\\[][^=:\\n]*(?=[=:])', cls: 'key' },
    { re: '"[^"]*"|\'[^\']*\'', cls: 'str' },
    { re: '\\b\\d+(?:\\.\\d+)?\\b', cls: 'num' },
  ],
  log: [
    { re: '\\b\\d{4}-\\d{2}-\\d{2}[ T]\\d{2}:\\d{2}:\\d{2}(?:[.,]\\d+)?\\b', cls: 'ts' },
    { re: '\\b(?:SEVERE|ERROR|FATAL)\\b', cls: 'err' },
    { re: '\\bWARN(?:ING)?\\b', cls: 'warn' },
    { re: '\\bINFO\\b', cls: 'info' },
    { re: '\\b(?:DEBUG|TRACE)\\b', cls: 'dbg' },
    { re: '\\b\\d+\\b', cls: 'num' },
  ],
  sh: [
    { re: '#[^\\n]*', cls: 'comment' },
    { re: '"(?:\\\\.|[^"\\\\])*"|\'[^\']*\'', cls: 'str' },
    { re: '\\$\\{[^}]*\\}|\\$[A-Za-z_]\\w*', cls: 'var' },
    { re: '\\b(?:if|then|else|elif|fi|for|while|do|done|case|esac|function|return|exit|export|local|set|echo|cd|exec|source|shift|read|java|sudo)\\b', cls: 'kw' },
    { re: '\\b\\d+\\b', cls: 'num' },
  ],
  bat: [
    { re: '^[ \\t]*(?:REM\\b[^\\n]*|::[^\\n]*)', cls: 'comment' },
    { re: '"[^"\\n]*"', cls: 'str' },
    { re: '%[A-Za-z0-9_]+%|![A-Za-z0-9_]+!', cls: 'var' },
    { re: '\\b(?:if|else|goto|for|in|do|set|setlocal|endlocal|call|echo|cd|chcp|copy|move|del|erase|mkdir|md|rmdir|rd|start|exit|pause|title|java|rem)\\b', cls: 'kw' },
    { re: '\\b\\d+\\b', cls: 'num' },
  ],
  ps1: [
    { re: '<#[\\s\\S]*?#>', cls: 'comment' },
    { re: '#[^\\n]*', cls: 'comment' },
    { re: '"(?:\\\\.|[^"\\\\])*"|\'[^\']*\'', cls: 'str' },
    { re: '\\$\\{[^}]*\\}|\\$[A-Za-z_]\\w*', cls: 'var' },
    { re: '\\b(?:function|param|if|elseif|else|foreach|for|while|do|switch|return|try|catch|finally|throw|break|continue|in|begin|process|end)\\b', cls: 'kw' },
    { re: '\\b\\d+(?:\\.\\d+)?\\b', cls: 'num' },
  ],
  mcfunction: [
    { re: '#[^\\n]*', cls: 'comment' },
    { re: '"(?:\\\\.|[^"\\\\])*"|\'[^\']*\'', cls: 'str' },
    { re: '@[aeprs](?:\\[[^\\]\\n]*\\])?', cls: 'var' },
    { re: '[~^]-?\\d+(?:\\.\\d+)?', cls: 'num' },
    { re: '\\b(?:execute|run|if|unless|as|at|positioned|align|anchored|facing|in|rotated|summon|give|tp|teleport|say|tellraw|title|playsound|scoreboard|tag|effect|particle|setblock|fill|clone|function|schedule|return|data|kill|spawnpoint|setworldspawn)\\b', cls: 'kw' },
    { re: '-?\\b\\d+(?:\\.\\d+)?\\b', cls: 'num' },
  ],
  code: [
    { re: '/\\*[\\s\\S]*?\\*/', cls: 'comment' },
    { re: '\\/\\/[^\\n]*|#[^\\n]*', cls: 'comment' },
    { re: '\\x22\\x22\\x22[\\s\\S]*?\\x22\\x22\\x22|\\x27\\x27\\x27[\\s\\S]*?\\x27\\x27\\x27', cls: 'str' },
    { re: '"(?:\\\\.|[^"\\\\])*"|\'(?:\\\\.|[^\'\\\\])*\'|`(?:\\\\.|[^`\\\\])*`', cls: 'str' },
    { re: '@[A-Za-z_]\\w*', cls: 'var' },
    { re: '\\b(?:public|private|protected|static|final|abstract|class|interface|enum|extends|implements|new|return|if|else|for|while|do|switch|case|default|break|continue|import|package|try|catch|finally|throw|throws|void|int|long|double|float|boolean|char|byte|short|var|let|const|function|async|await|export|from|def|self|None|True|False|elif|lambda|pass|with|as|global|print|yield|fun|val|when|companion)\\b', cls: 'kw' },
    { re: '\\b\\d+(?:\\.\\d+)?\\b', cls: 'num' },
  ],
}

// 全文着色字符上限(与桌面端 ServerFilesPageHighlight.h 的 kMaxHighlightChars 一致,600000):
export const HL_MAX = 600000
// 单次按键就重扫全文的上限:更大的文件把着色延后 200ms —— 文本层(透明 textarea)
// 始终实时可见,只是颜色稍晚一步,避免几百 KB 文件里每敲一个字跑一遍正则。
export const HL_SYNC_MAX = 200000
// 行号槽上限:行数过多时(V8 建几万个 DOM 节点会明显拖慢输入)只显示编辑器本身。
export const GUTTER_MAX_LINES = 5000
// 行高与内边距必须与 CSS 里的 --ed-line / padding-top 完全一致,否则当前行高亮条错位。
export const ED_LINE_HEIGHT = 19
export const ED_PAD_TOP = 8

export const HL_MODE_NAMES: Record<string, string> = {
  json: 'JSON', yaml: 'YAML', xml: 'XML', ini: 'Properties/INI', log: '日志',
  sh: 'Shell', bat: '批处理', ps1: 'PowerShell', mcfunction: 'mcfunction',
  code: '源码', text: '纯文本',
}

export function escHtml(s: string) {
  return s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;')
}

// 扩展名 → 语法模式。与桌面端 ServerFilesPage.xaml.cpp 的 modeForPath 一一对应:
export function modeForPath(path: string, content: string): string {
  const low = path.toLowerCase()
  if (low.endsWith('.json') || low.endsWith('.mcmeta') || low.endsWith('.json5') || low.endsWith('.jsonc')) return 'json'
  if (low.endsWith('.yml') || low.endsWith('.yaml')) return 'yaml'
  if (low.endsWith('.xml') || low.endsWith('.xsd')) return 'xml'
  if (/\.(ini|properties|conf|cfg|toml|env|lock|editorconfig)$/.test(low)) return 'ini'
  if (low.endsWith('.log')) return 'log'
  if (low.endsWith('.bat') || low.endsWith('.cmd')) return 'bat'
  if (low.endsWith('.ps1') || low.endsWith('.psm1')) return 'ps1'
  if (low.endsWith('.mcfunction')) return 'mcfunction'
  if (low.endsWith('.sh') || low.endsWith('.bash') || low.endsWith('.zsh')) return 'sh'
  if (/\.(java|kt|kts|groovy|gradle|js|mjs|cjs|ts|tsx|jsx|py|rb|php|lua|rs|c|h|cpp|hpp|cs|sql|zs|sk)$/.test(low)) return 'code'
  const head = content.slice(0, 400).trimStart()
  const firstLine = (head.split('\n')[0] ?? '').trim()
  if (/^\[[A-Za-z0-9_.\- ]+\]$/.test(firstLine)) return 'ini'
  if (head.startsWith('{') || head.startsWith('[')) return 'json'
  if (head.startsWith('<')) return 'xml'
  if (/^[ \t]*[#;]/.test(head) || /^[^=\n]+=/.test(head)) return 'ini'
  if (/^\d{4}-\d{2}-\d{2}/.test(head)) return 'log'
  return 'text'
}

// 单趟扫描:按规则顺序合成一条交替正则,未命中的文本转义后原样输出。
// 先转义再包 span(escHtml 不做引号转义,正则里也不会引入标签,无注入面)。
export function highlightCode(text: string, mode: string): string {
  if (!text) return ''
  // 超过上限:返回空串(调用方根本不渲染 <pre>),避免几 MB 的无用转义。
  if (text.length > HL_MAX) return ''
  const rules = HL_RULES[mode]
  if (!rules || !rules.length) return escHtml(text)
  let re: RegExp
  try {
    // 'i' 与桌面端一致:bat 的 REM、日志级别、关键字都按大小写不敏感匹配。
    re = new RegExp(rules.map((r) => '(' + r.re + ')').join('|'), 'gmi')
  } catch {
    return escHtml(text)
  }
  let out = ''
  let last = 0
  let m: RegExpExecArray | null
  while ((m = re.exec(text)) !== null) {
    if (m[0] === '') { re.lastIndex++; continue }
    out += escHtml(text.slice(last, m.index))
    let cls = ''
    for (let i = 0; i < rules.length; i++) {
      if (m[i + 1] !== undefined) { cls = rules[i].cls; break }
    }
    out += '<span class="tk-' + cls + '">' + escHtml(m[0]) + '</span>'
    last = m.index + m[0].length
  }
  out += escHtml(text.slice(last))
  return out
}

// 调色板跟随主题(html[data-theme] / 系统偏好),与 Windows 的浅色/深色两套一致。
export const HL_PALETTE_LIGHT: Record<string, string> = {
  '--tk-def': '#1F1F1F', '--tk-key': '#0451A5', '--tk-str': '#A31515', '--tk-num': '#098658',
  '--tk-kw': '#0000FF', '--tk-comment': '#008000', '--tk-ts': '#6B7280',
  '--tk-info': '#2563EB', '--tk-warn': '#B45309', '--tk-err': '#DC2626', '--tk-dbg': '#9A9A9A',
  '--tk-var': '#267F99',
}

export const HL_PALETTE_DARK: Record<string, string> = {
  '--tk-def': '#D4D4D4', '--tk-key': '#9CDCFE', '--tk-str': '#CE9178', '--tk-num': '#B5CEA8',
  '--tk-kw': '#C586C0', '--tk-comment': '#6A9955', '--tk-ts': '#8B949E',
  '--tk-info': '#58A6FF', '--tk-warn': '#D29922', '--tk-err': '#F85149', '--tk-dbg': '#6E7681',
  '--tk-var': '#4EC9B0',
}
