// Answers of requests sent at page load, before the app runs (see index.html). Each is used at most
// once, soon, and only for the same request of the same session; any change made from here drops them all.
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

export const takeEarly = (url: string, params?: object, token?: string): Promise<any> | undefined => {
  // Only requests without parameters are sent early.
  if (Object.values(params ?? {}).some((value) => value !== undefined)) {
    return undefined;
  }
  const key = url + "[]";
  const entry = early[key];
  delete early[key];
  return entry && entry.token === token && entry.expires > Date.now() ? entry.answer : undefined;
};

export const dropEarly = () => Object.keys(early).forEach((key) => delete early[key]);
