// DOM 翻译器:与 Windows 版 I18nApply 同思路——按整串匹配把界面中文替换为英文。
// 词典来自 Windows 版 CCGSLI18n.cpp(自动生成)+ 应用自有的 zh→en 映射。
import { winDict } from './strings/winDict'
import { appZhToEn } from './strings'

export type Locale = 'zh-CN' | 'en-US'

const dict: Record<string, string> = { ...winDict, ...appZhToEn }

const prefixKeys = Object.keys(dict)
  .filter((k) => k.length >= 2)
  .sort((a, b) => b.length - a.length)

const ATTRS = ['placeholder', 'title', 'aria-label', 'alt', 'header']

let current: Locale = 'zh-CN'
let observer: MutationObserver | null = null
const textOriginals = new WeakMap<Text, string>()
const attrOriginals = new WeakMap<Element, Record<string, string>>()
let applying = false

function translateOne(text: string): string {
  const trimmed = text.trim()
  if (!trimmed) return text
  const lead = text.slice(0, text.length - text.trimStart().length)
  const trail = text.slice(text.trimEnd().length)
  const hit = dict[trimmed]
  if (hit !== undefined) return lead + hit + trail
  for (const key of prefixKeys) {
    if (trimmed.length > key.length && trimmed.startsWith(key)) {
      return lead + dict[key] + trimmed.slice(key.length) + trail
    }
  }
  return text
}

function processTextNode(node: Text) {
  if (!textOriginals.has(node)) textOriginals.set(node, node.data)
  const original = textOriginals.get(node) as string
  if (current === 'en-US') {
    const translated = translateOne(original)
    if (node.data !== translated) node.data = translated
  } else if (node.data !== original) {
    node.data = original
  }
}

function processElement(el: Element) {
  let saved = attrOriginals.get(el)
  if (!saved) {
    saved = {}
    for (const a of ATTRS) {
      const v = el.getAttribute(a)
      if (v) saved[a] = v
    }
    if (Object.keys(saved).length) attrOriginals.set(el, saved)
  }
  for (const a of ATTRS) {
    const original = saved[a]
    if (original === undefined) continue
    if (current === 'en-US') {
      const translated = translateOne(original)
      if (el.getAttribute(a) !== translated) el.setAttribute(a, translated)
    } else if (el.getAttribute(a) !== original) {
      el.setAttribute(a, original)
    }
  }
}

function walk(root: Node) {
  if (root.nodeType === Node.TEXT_NODE) {
    processTextNode(root as Text)
    return
  }
  if (root.nodeType === Node.ELEMENT_NODE) processElement(root as Element)
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT | NodeFilter.SHOW_ELEMENT)
  let n = walker.nextNode()
  while (n) {
    if (n.nodeType === Node.TEXT_NODE) processTextNode(n as Text)
    else processElement(n as Element)
    n = walker.nextNode()
  }
}

export function applyDomI18n(locale: Locale) {
  current = locale
  const root = document.getElementById('app')
  if (!root) return
  applying = true
  try {
    walk(root)
  } finally {
    applying = false
  }
  if (locale === 'en-US') {
    if (!observer) {
      observer = new MutationObserver((records) => {
        if (applying) return
        applying = true
        try {
          for (const rec of records) {
            if (rec.type === 'characterData') {
              const node = rec.target as Text
              textOriginals.set(node, node.data)
              processTextNode(node)
            } else if (rec.type === 'attributes') {
              const el = rec.target as Element
              attrOriginals.delete(el)
              processElement(el)
            } else {
              rec.addedNodes.forEach((n) => walk(n))
              if (rec.target.nodeType === Node.ELEMENT_NODE) {
                processElement(rec.target as Element)
              }
            }
          }
        } finally {
          applying = false
        }
      })
      observer.observe(root, {
        childList: true,
        subtree: true,
        characterData: true,
        attributes: true,
        attributeFilter: ATTRS,
      })
    }
  } else if (observer) {
    observer.disconnect()
    observer = null
  }
}
