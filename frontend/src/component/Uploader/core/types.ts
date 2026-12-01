import { ConflictChoice, StoragePolicy, UploadCredential } from "../../../api/explorer.ts";
import { ChunkProgress } from "./uploader/chunk";

export enum TaskType {
  file,
  resumeHint,
}

// Fylvo: the files added at once. What to do with taken names is asked once for all of them ("none":
// the question was closed). Only "replace" counts just for the files the question was about.
export interface UploadBatch {
  canReplace: boolean;
  dst: string;
  conflict?: Exclude<ConflictChoice, "replace"> | "none";
}

export interface Task {
  type: TaskType;
  name: string;
  // Fylvo: the account that queued it (SessionManager.accountId). Only this one resumes it.
  account: string;
  size: number;
  policy: StoragePolicy;
  dst: string;
  file: File;
  // Set when the upload starts.
  blob?: Blob;
  child?: Task[];
  session?: UploadCredential;
  chunkProgress: ChunkProgress[];
  resumed: boolean;
  overwrite?: boolean;
  batch?: UploadBatch;
  // Fylvo: the name before it got a number, and that number.
  originalName?: string;
  nameNumber?: number;
}

type Nullable<T> = T | null;

export interface OneDriveError {
  error: {
    code: string;
    message: string;
    innererror?: {
      code: string;
    };
    retryAfterSeconds?: number;
  };
}

export interface OneDriveChunkResponse {
  expirationDateTime: string;
  nextExpectedRanges: string[];
}

export interface QiniuChunkResponse {
  etag: string;
  md5: string;
}

export interface QiniuError {
  error: string;
}

export interface QiniuPartsInfo {
  etag: string;
  partNumber: number;
}

export interface QiniuFinishUploadRequest {
  parts: QiniuPartsInfo[];
  mimeType?: string;
}

export interface UpyunError {
  message: string;
  code: number;
}

export interface S3Part {
  ETag: string;
  PartNumber: number;
}
