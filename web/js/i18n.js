// Texts live in /i18n/<language>.json. To add a language, copy en.json,
// translate it and add a line here.
export const LANGUAGES = { en: 'English', es: 'Español', bg: 'Български' };

let texts = {};
export let lang = 'en';

export async function setLanguage(want) {
  if (!LANGUAGES[want]) {
    want = navigator.languages.map((l) => l.slice(0, 2)).find((l) => LANGUAGES[l]) || 'en';
  }
  texts = await (await fetch(`/i18n/${want}.json`)).json();
  lang = document.documentElement.lang = want;
}

export const t = (key, values = {}) => (texts[key] ?? key).replace(/\{(\w+)\}/g, (_, k) => values[k] ?? '');
export const has = (key) => key in texts;
