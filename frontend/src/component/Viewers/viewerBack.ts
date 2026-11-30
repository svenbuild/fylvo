import { useLayoutEffect, useRef } from "react";

// Fylvo: while a viewer is open, the browser history has one entry more, for the same page. Back leaves
// that entry: the viewer closes the way its own close button does, and the folder stays as it was.

interface Layer {
  close: () => void;
}

const mark = "fylvoViewer";
const layers: Layer[] = [];
// The page the entry was added on.
let page = "";
// Back left the entry while a viewer was open.
let left = false;
// A step through the history made here, until the browser tells it is done.
let stepping: ReturnType<typeof setTimeout> | undefined;

const marked = () => !!window.history.state?.[mark];

function step(delta: number) {
  stepping = setTimeout(stepped, 1000);
  window.history.go(delta);
}

function stepped() {
  clearTimeout(stepping);
  stepping = undefined;
  settle();
}

// The entry is there exactly while a viewer is open. Done a moment later, as one viewer may hand over to
// another, and one that closed may have opened another page.
function settle() {
  setTimeout(() => {
    if (stepping !== undefined) {
      return;
    }
    if (layers.length > 0 && !marked()) {
      if (left) {
        // It stays open (it asks first, or is saving).
        step(1);
      } else {
        page = window.location.href;
        window.history.pushState({ ...window.history.state, [mark]: true }, "");
      }
    } else if (layers.length == 0 && marked()) {
      step(-1);
    }
    left = false;
  });
}

window.addEventListener("popstate", () => {
  if (stepping !== undefined) {
    stepped();
    return;
  }
  if (!marked() && layers.length > 0 && window.location.href == page) {
    left = true;
    layers[layers.length - 1].close();
  }
  settle();
});

// An entry left from before a reload.
if (marked()) {
  settle();
}

export function useViewerBack(open: boolean, close: () => void) {
  const closeRef = useRef(close);
  closeRef.current = close;
  useLayoutEffect(() => {
    if (!open) {
      return;
    }
    const layer = { close: () => closeRef.current() };
    layers.push(layer);
    settle();
    return () => {
      layers.splice(layers.indexOf(layer), 1);
      settle();
    };
  }, [open]);
}
