import React from "react";
import ReactDOM from "react-dom/client";
import { Provider } from "react-redux";
import { store } from "./redux/store.ts";
import { router } from "./router";
import { RouterProvider } from "react-router-dom";
import { NuqsAdapter } from "nuqs/adapters/react-router/v6";
import "@fontsource-variable/inter";
import { reloadOnMissingChunk } from "./fylvoChunkReload.ts";

reloadOnMissingChunk();

const start = () =>
  ReactDOM.createRoot(document.getElementById("root")!).render(
    <Provider store={store}>
      <NuqsAdapter>
        {/* Fylvo: as a transition, the page still shows the address before and goes to the new one again and again. */}
        <RouterProvider router={router} useTransitions={false}></RouterProvider>
      </NuqsAdapter>
    </Provider>,
  );

// This script is async: from the cache it can run before the rest of index.html has arrived.
if (document.getElementById("root")) {
  start();
} else {
  document.addEventListener("DOMContentLoaded", start);
}
