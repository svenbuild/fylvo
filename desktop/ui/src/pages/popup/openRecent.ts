import { invoke } from "@tauri-apps/api/core";
import { message } from "@tauri-apps/plugin-dialog";

export async function openRecent(path: string, parent = false) {
  try {
    await invoke("open_recent_file", { path, parent });
  } catch (error) {
    await message(String(error), { kind: "error" });
  }
}
