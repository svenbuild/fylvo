import SessionManager from "./index.ts";

// Fylvo: a page whose sign-in has ended (SessionManager.ended) is loaded anew.

const noticeKey = "fylvo_notice";

export interface LoadAnewOptions {
  // The user agreed to leave what is unfinished here, the browser does not ask again.
  agreed?: boolean;
  // A message the next page shows.
  notice?: string;
}

// Added before any other: the listeners of the window are called in the order they were added.
let leaving = false;
window.addEventListener("beforeunload", (e) => leaving && e.stopImmediatePropagation(), { capture: true });

export const loadAnew = (url?: string, { agreed, notice }: LoadAnewOptions = {}) => {
  if (agreed) {
    leaving = true;
  }
  if (notice) {
    try {
      sessionStorage.setItem(noticeKey, notice);
    } catch (e) {}
  }
  if (url) {
    window.location.replace(url);
  } else {
    window.location.reload();
  }
};

// Downloads this page writes itself, which break off when it is left. The browser is not told about them: it
// would ask with every other download as well.
let downloads = 0;

export const downloading = () => downloads > 0;

export const whileDownloading = async <T>(download: Promise<T>): Promise<T> => {
  downloads++;
  try {
    return await download;
  } finally {
    downloads--;
  }
};

export const takeNotice = (): string | undefined => {
  try {
    const notice = sessionStorage.getItem(noticeKey);
    sessionStorage.removeItem(noticeKey);
    return notice ?? undefined;
  } catch (e) {
    return undefined;
  }
};

// Back, to a page as the browser kept it, from before the account changed.
window.addEventListener("pageshow", (e) => {
  if (e.persisted && (SessionManager.ended || !SessionManager.isCurrent())) {
    loadAnew();
  }
});
