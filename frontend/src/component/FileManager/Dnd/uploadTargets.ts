import { MutableRefObject } from "react";

// Fylvo: the elements on which files from the computer can be dropped, each with the address of its
// folder (see useFileDrag; undefined when it is no folder).
const targets = new WeakMap<Element, MutableRefObject<string | undefined>>();

export const setUploadTarget = (element: unknown, uri: MutableRefObject<string | undefined>) => {
  if (element instanceof Element) {
    targets.set(element, uri);
  }
};

// The folder of the innermost such element at or above this one.
export const uploadTargetOf = (at: EventTarget | null): string | undefined => {
  for (let e = at instanceof Element ? at : null; e; e = e.parentElement) {
    const uri = targets.get(e)?.current;
    if (uri) {
      return uri;
    }
  }
  return undefined;
};
