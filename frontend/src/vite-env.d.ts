/// <reference types="vite/client" />

declare const __FYLVO_BUILD__: string;

// Not in the DOM types of TypeScript: only Chromium has it.
interface Navigator {
  userAgentData?: { platform: string };
}
