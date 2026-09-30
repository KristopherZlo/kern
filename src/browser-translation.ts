type Availability = 'unavailable' | 'downloadable' | 'downloading' | 'available'
type Detection = { detectedLanguage: string; confidence: number }
type Detector = { detect: (text: string) => Promise<Detection[]>; destroy?: () => void }
type TranslatorInstance = { translate: (text: string) => Promise<string>; destroy?: () => void }
type TranslatableMessage = { body: string[]; html?: string }

type TranslationWindow = Window & typeof globalThis & {
  LanguageDetector?: { availability: () => Promise<Availability>; create: () => Promise<Detector> }
  Translator?: {
    availability: (options: { sourceLanguage: string; targetLanguage: string }) => Promise<Availability>
    create: (options: { sourceLanguage: string; targetLanguage: string }) => Promise<TranslatorInstance>
  }
}

const translationWindow = () => window as TranslationWindow

export const supportedTranslationLanguages = [
  'ar', 'bg', 'bn', 'cs', 'da', 'de', 'el', 'en', 'es', 'fi', 'fr', 'he', 'hi', 'hr', 'hu', 'id', 'it', 'ja', 'kn', 'ko',
  'lt', 'mr', 'nl', 'no', 'pl', 'pt', 'ro', 'ru', 'sk', 'sl', 'sv', 'ta', 'te', 'th', 'tr', 'uk', 'vi', 'zh', 'zh-Hant',
] as const

export const browserTranslationAvailable = () => Boolean(translationWindow().LanguageDetector && translationWindow().Translator)

export const browserTranslationTarget = () => {
  const language = navigator.languages.find(Boolean) ?? navigator.language ?? 'en'
  const exact = language.toLowerCase() === 'zh-hant' || language.toLowerCase().startsWith('zh-tw') ? 'zh-Hant' : language.split('-')[0].toLowerCase()
  return supportedTranslationLanguages.some(candidate => candidate === exact) ? exact : 'en'
}

export const translationTargetName = (language = browserTranslationTarget()) => {
  try {
    return new Intl.DisplayNames([navigator.language], { type: 'language' }).of(language) ?? language.toUpperCase()
  } catch {
    return language.toUpperCase()
  }
}

export const bestDetectedLanguage = (results: Detection[]) =>
  results.find(result => result.detectedLanguage && result.detectedLanguage !== 'und')?.detectedLanguage

export const translationErrorMessage = (error: unknown) => {
  if (error instanceof DOMException) {
    if (error.name === 'NotAllowedError') return 'Chrome needs another click to download the translation model. Try again.'
    if (error.name === 'NetworkError') return 'Chrome could not download the translation model. Check the connection and try again.'
    if (error.name === 'QuotaExceededError') return 'This message is too large for the browser translator.'
    if (error.name === 'NotSupportedError') return 'This language pair is not supported by Chrome.'
  }
  return error instanceof Error && error.message ? error.message : 'The message could not be translated on this device.'
}

const chunks = (text: string) => {
  const result: string[] = []
  for (const paragraph of text.split(/\n{2,}/)) {
    if (paragraph.length <= 3000) {
      result.push(paragraph)
      continue
    }
    for (let index = 0; index < paragraph.length; index += 3000) result.push(paragraph.slice(index, index + 3000))
  }
  return result.filter(Boolean)
}

export const isTranslatableText = (text: string) => {
  const value = text.trim()
  return /\p{L}/u.test(value)
    && !/^(?:https?:\/\/|www\.)\S+$/i.test(value)
    && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value)
}

const translateText = async (translator: TranslatorInstance, text: string) => {
  const translated: string[] = []
  for (const chunk of chunks(text)) translated.push(await translator.translate(chunk))
  return translated.join('\n\n')
}

const withBrowserTranslator = async <T>(sourceText: string, targetLanguage: string, translate: (translator?: TranslatorInstance) => Promise<T>) => {
  const { LanguageDetector, Translator } = translationWindow()
  if (!LanguageDetector || !Translator) throw new Error('Browser translation is unavailable')
  if (await LanguageDetector.availability() === 'unavailable') throw new Error('Language detection is unavailable')
  const detector = await LanguageDetector.create()
  let sourceLanguage: string | undefined
  try {
    sourceLanguage = bestDetectedLanguage(await detector.detect(sourceText.slice(0, 4000)))
  } finally {
    detector.destroy?.()
  }
  if (!sourceLanguage) throw new Error('The message language could not be detected.')
  if (sourceLanguage.split('-')[0] === targetLanguage.split('-')[0]) return { result: await translate(), sourceLanguage, targetLanguage }
  const options = { sourceLanguage, targetLanguage }
  if (await Translator.availability(options) === 'unavailable') throw new Error('This language pair is not supported by Chrome.')
  const translator = await Translator.create(options)
  try {
    return { result: await translate(translator), sourceLanguage, targetLanguage }
  } finally {
    translator.destroy?.()
  }
}

export const translateMessageInBrowser = async (message: TranslatableMessage, targetLanguage = browserTranslationTarget()) => {
  let document: Document | undefined
  const textNodes: Text[] = []
  if (message.html) {
    document = new DOMParser().parseFromString(message.html, 'text/html')
    const walker = document.createTreeWalker(document.body, NodeFilter.SHOW_TEXT)
    for (let node = walker.nextNode(); node; node = walker.nextNode()) {
      const text = node as Text
      if (text.parentElement?.closest('code') || !isTranslatableText(text.data)) continue
      textNodes.push(text)
    }
  }
  const sourceText = (document ? textNodes.map(node => node.data) : message.body.filter(isTranslatableText)).join('\n').trim()
  if (!sourceText) throw new Error('The message does not contain text to translate.')
  const translated = await withBrowserTranslator(sourceText, targetLanguage, async translator => {
    if (!translator) return { body: message.body, html: message.html }
    if (document) {
      for (const node of textNodes) {
        const leading = node.data.match(/^\s*/)?.[0] ?? ''
        const trailing = node.data.match(/\s*$/)?.[0] ?? ''
        const value = node.data.slice(leading.length, node.data.length - trailing.length)
        node.data = leading + await translateText(translator, value) + trailing
      }
      return { body: message.body, html: document.body.innerHTML }
    }
    const body: string[] = []
    for (const paragraph of message.body) body.push(isTranslatableText(paragraph) ? await translateText(translator, paragraph) : paragraph)
    return { body }
  })
  return { ...translated.result, sourceLanguage: translated.sourceLanguage, targetLanguage: translated.targetLanguage }
}
