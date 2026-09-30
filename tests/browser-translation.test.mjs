import assert from 'node:assert/strict'
import test from 'node:test'
import { bestDetectedLanguage, isTranslatableText, translationErrorMessage } from '../.tools/tests/browser-translation.js'

test('translation accepts the best detected language without an arbitrary confidence threshold', () => {
  assert.equal(bestDetectedLanguage([{ detectedLanguage: 'en', confidence: 0.12 }]), 'en')
  assert.equal(bestDetectedLanguage([{ detectedLanguage: 'und', confidence: 0 }]), undefined)
})

test('translation keeps the useful browser error', () => {
  assert.equal(translationErrorMessage(new Error('Language pack download failed.')), 'Language pack download failed.')
})

test('translation leaves addresses and standalone links intact', () => {
  assert.equal(isTranslatableText('Open the account page'), true)
  assert.equal(isTranslatableText('https://example.com/account?id=42'), false)
  assert.equal(isTranslatableText('hello@example.com'), false)
  assert.equal(isTranslatableText('\u034f \u200c \ufeff'), false)
})
