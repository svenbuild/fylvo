import i18n from "i18next";
import { initReactI18next } from "react-i18next";
import Backend from "i18next-http-backend";
import LanguageDetector from "i18next-browser-languagedetector";

const supportedLngs = ['en-US', 'de', 'fr', 'es', 'pl', 'it', 'pt-BR'];

// Fylvo: Windows reports regional languages such as "de-CH" or "en-GB". Use the supported
// language with the same base ("de", "en-US"), and English if there is none.
export function toSupportedLanguage(lng: string): string {
  const parts = lng.toLowerCase().split(/[-_]/);
  const exact = supportedLngs.find((code) => code.toLowerCase() === lng.toLowerCase());
  return exact ?? supportedLngs.find((code) => code.split("-")[0] === parts[0]) ?? "en-US";
}

i18n
  .use(Backend)
  .use(LanguageDetector)
  .use(initReactI18next)
  .init({
    fallbackLng: "en-US",
    debug: import.meta.env.DEV,
    ns: ["common"],
    load: "currentOnly",
    defaultNS: "common",
    interpolation: {
      escapeValue: false,
    },
    backend: {
      loadPath: "/locales/{{lng}}/{{ns}}.json",
    },
    supportedLngs,
    detection: {
      convertDetectedLanguage: toSupportedLanguage,
      // Order of detection: URL query param first, then other methods
      order: ['querystring', 'navigator', 'htmlTag'],
      // Look for 'lng' in query string
      lookupQuerystring: 'lng',
      // Cache the detected language
      caches: [],
    },
  });

i18n.on("languageChanged", (lng) => {
  document.documentElement.setAttribute("lang", lng);
});

export const languages = [
  {
    code: "en-US",
    displayName: "English",
  },
  {
    code: "de",
    displayName: "Deutsch",
  },
  {
    code: "fr",
    displayName: "Français",
  },
  {
    code: "es",
    displayName: "Español",
  },
  {
    code: "pl",
    displayName: "Polski",
  },
  {
    code: "it",
    displayName: "Italiano",
  },
  {
    code: "pt-BR",
    displayName: "Português",
  },
];

export default i18n;
