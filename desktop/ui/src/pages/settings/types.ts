export interface DriveInfo {
  id: string;
  name: string;
  instance_url: string;
  sync_path: string;
  icon_path?: string;
  raw_icon_path?: string;
  enabled: boolean;
  user_id: string;
  remote_path: string
  status: DriveStatus;
  // Fylvo: why the drive could not be started, when it is unavailable.
  start_error: string | null;
  capacity?: CapacitySummary;
  // Fylvo: shared folder the user may only read.
  read_only: boolean;
  // Fylvo: mass deletions waiting for the user's answer.
  held_deletions: HeldDeletion[];
  // Fylvo: the drive letter the folder also shows as (null = off), and whether it works.
  drive_letter: string | null;
  drive_letter_state: "off" | "active" | "conflict";
  // Fylvo (Linux): sync folder or virtual drive, and the state of a virtual drive.
  mode: "sync" | "drive";
  vfs: VfsStatus | null;
}

export interface VfsStatus {
  online: boolean;
  cache_used: number;
  cache_limit: number;
  pinned_bytes: number;
  pins: string[];
  changes_waiting: number;
  changes_failed: number;
}

// Fylvo: "server" = deleted on this PC, would be deleted on the server;
// "local" = deleted on the server, would be deleted on this PC.
export interface HeldDeletion {
  side: "server" | "local";
  count: number;
  // Fylvo: sent back on confirm, so the answer matches what was shown.
  version: number;
}

export type DriveStatus = "active" | "event_push_lost" | "credential_expired" | "unavailable";

export interface CapacitySummary {
  total: number;
  used: number;
  label: string;
}
