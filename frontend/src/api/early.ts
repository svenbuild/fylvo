// Answers of requests that were sent before they are needed: at page load (see index.html) and when
// the mouse goes down on a folder. Each is used at most once, soon, and only for the same request of
// the same session; any change made from here drops them all.
interface EarlyAnswer {
  token?: string;
  expires: number;
  // undefined: failed, the request is sent as usual.
  answer: Promise<any>;
}

declare global {
  interface Window {
    fylvoEarly?: { [key: string]: EarlyAnswer };
  }
}

const early: { [key: string]: EarlyAnswer } = (window.fylvoEarly ??= {});

const keyOf = (url: string, params?: object) =>
  url +
  JSON.stringify(
    Object.entries(params ?? {})
      .filter(([, value]) => value !== undefined)
      .sort(([a], [b]) => (a < b ? -1 : 1)),
  );

export const addEarly = (url: string, params: object | undefined, token: string | undefined, answer: Promise<any>) => {
  early[keyOf(url, params)] = { token, expires: Date.now() + 1000, answer: answer.catch(() => undefined) };
};

export const takeEarly = (url: string, params?: object, token?: string): Promise<any> | undefined => {
  const key = keyOf(url, params);
  const entry = early[key];
  delete early[key];
  return entry && entry.token === token && entry.expires > Date.now() ? entry.answer : undefined;
};

export const dropEarly = () => Object.keys(early).forEach((key) => delete early[key]);
