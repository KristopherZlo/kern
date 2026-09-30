type Availability = 'unavailable' | 'downloadable' | 'downloading' | 'available'
type Detector = { detect: (text: string) => Promise<{ detectedLanguage: string; confidence: number }[]>; destroy?: () => void }
type TranslatorInstance = { translate: (text: string) => Promise<string>; destroy?: () => void }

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

export const externalTranslationURL = (text: string, targetLanguage = browserTranslationTarget()) =>
  `https://translate.google.com/?sl=auto&tl=${encodeURIComponent(targetLanguage)}&text=${encodeURIComponent(text.slice(0, 3500))}&op=translate`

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

export const translateInBrowser = async (text: string, targetLanguage = browserTranslationTarget()) => {
  const { LanguageDetector, Translator } = translationWindow()
  if (!LanguageDetector || !Translator) throw new Error('Browser translation is unavailable')
  if (await LanguageDetector.availability() === 'unavailable') throw new Error('Language detection is unavailable')
  const detector = await LanguageDetector.create()
  let sourceLanguage = 'und'
  try {
    const [result] = await detector.detect(text.slice(0, 4000))
    if (result && result.confidence >= 0.4) sourceLanguage = result.detectedLanguage
  } finally {
    detector.destroy?.()
  }
  if (sourceLanguage === 'und') throw new Error('Message language could not be detected')
  if (sourceLanguage.split('-')[0] === targetLanguage.split('-')[0]) return { text, sourceLanguage, targetLanguage }
  const options = { sourceLanguage, targetLanguage }
  if (await Translator.availability(options) === 'unavailable') throw new Error('This language pair is unavailable')
  const translator = await Translator.create(options)
  try {
    const translated = await Promise.all(chunks(text).map(chunk => translator.translate(chunk)))
    return { text: translated.join('\n\n'), sourceLanguage, targetLanguage }
  } finally {
    translator.destroy?.()
  }
}
