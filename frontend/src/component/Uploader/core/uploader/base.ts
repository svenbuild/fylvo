// base class of all uploaders
import axios, { CanceledError, CancelTokenSource } from "axios";
import { ConflictChoice, EncryptionCipher, PolicyType } from "../../../../api/explorer.ts";
import CrUri from "../../../../util/uri.ts";
import { createUploadSession, deleteUploadSession } from "../api";
import { isCaseConflict, isNetworkError, UploaderError } from "../errors";
import UploadManager from "../index";
import Logger from "../logger";
import { Task } from "../types";
import * as utils from "../utils";
import { CancelToken } from "../utils/request";
import { validate } from "../utils/validator";
import { EncryptedBlob } from "./encrypt/blob.ts";
import { inConnectedStorage, limiter } from "../../../../api/connected.ts";

export enum Status {
  added,
  resumable,
  initialized,
  queued,
  preparing,
  processing,
  finishing,
  finished,
  error,
  canceled,
}

export interface UploadHandlers {
  onTransition: (newStatus: Status) => void;
  onError: (err: Error) => void;
  onProgress: (data: UploadProgress) => void;
  onMsg: (msg: string, color: MessageColor) => void;
}
export type MessageColor = "error" | "default" | "success" | "warning" | "info" | "loading" | undefined;

export interface UploadProgress {
  total: ProgressCompose;
  chunks?: ProgressCompose[];
}

export interface ProgressCompose {
  size: number;
  loaded: number;
  percent: number;
  fromCache?: boolean;
}

export interface Progress {
  total?: number;
  loaded: number;
}

export interface RetryOption {
  overwrite?: boolean;
  new_name?: string;
}

const resumePolicy = [
  PolicyType.local,
  PolicyType.remote,
  PolicyType.qiniu,
  PolicyType.oss,
  PolicyType.onedrive,
  PolicyType.s3,
  PolicyType.ks3,
];
const deleteUploadSessionDelay = 500;
const maxNameNumber = 100;

export const uploadPromisePool: {
  [key: string]: {
    resolve: (value: Task | PromiseLike<Task>) => void;
    reject: (reason?: any) => void;
  };
} = {};

// Fylvo: tells who waits for an upload that there will be none.
export const rejectUpload = (promiseId: string | undefined, reason: any) => {
  if (promiseId) {
    uploadPromisePool[promiseId]?.reject(reason);
    delete uploadPromisePool[promiseId];
  }
};

// Fylvo: uploads into connected storages go at most two at a time; the server talks to the
// provider with at most two requests per account.
const connectedUploads = limiter(2);

export default abstract class Base {
  public child?: Base[];
  public status: Status = Status.added;
  public error?: Error;
  // Fylvo: failed because the server could not be reached; the manager tries again by itself.
  public waiting = false;
  public progress?: UploadProgress;

  public id = ++Base.id;
  private static id = 0;

  protected logger: Logger;
  protected subscriber: UploadHandlers;
  // used to cancel the request
  protected cancelToken: CancelTokenSource = CancelToken.source();
  // Fylvo: set by the user's cancel, apart from the token the chunk pool also cancels on errors.
  protected canceledByUser = false;
  // Fylvo: the connection was lost with everything sent, so it may be stored: the server is asked before
  // anything is sent again.
  protected outcomeOpen = false;

  public lastTime = Date.now();
  public startTime = Date.now();
  public promiseId: string | undefined;

  constructor(
    public task: Task,
    protected manager: UploadManager,
  ) {
    this.logger = new Logger(this.manager.logger.level, "UPLOADER", this.id);
    this.logger.info("Initialize new uploader for task: ", task);
    this.subscriber = {
      /* eslint-disable @typescript-eslint/no-empty-function */
      onTransition: (_newStatus: Status) => {},
      onError: (_err: Error) => {},
      onProgress: (_data: UploadProgress) => {},
      onMsg: (_msg, _color: MessageColor) => {},
      /* eslint-enable @typescript-eslint/no-empty-function */
    };
  }

  public subscribe = (handlers: UploadHandlers) => {
    this.subscriber = handlers;
  };

  // Fylvo: whether the file whose name is taken can be replaced.
  public get replaceable(): boolean {
    return !this.task.overwrite && !isCaseConflict(this.error) && this.task.batch?.canReplace !== false;
  }

  public start = async () => {
    this.logger.info("Activate uploading task");
    this.transit(Status.initialized);
    this.lastTime = this.startTime = Date.now();

    try {
      validate(this.task.file, this.task.policy);
    } catch (e) {
      this.logger.error("File validate failed with error:", e);
      this.setError(e as Error);
      return;
    }

    this.logger.info("Enqueued in manager pool");
    this.transit(Status.queued);
    this.manager.pool.enqueue(this).catch((e) => {
      this.logger.info("Upload task failed with error:", e);
      this.setError(e);
    });
  };

  public run = async () => {
    if (!inConnectedStorage(this.task.dst)) {
      return this.runTask();
    }
    // Fylvo: the place is taken before the session is opened, and kept until the end.
    await connectedUploads(async (_waited) => {
      // Cancelled while it waited for its place: nothing is opened.
      if (this.canceledByUser) {
        return;
      }
      await this.runTask();
    });
  };

  private runTask = async () => {
    this.logger.info("Start upload task, create upload session...");
    this.transit(Status.preparing);
    if (this.outcomeOpen) {
      if (await this.storedAlready()) {
        this.transit(Status.finished);
        return;
      }
      if (this.canceledByUser) {
        return;
      }
    }
    const cachedInfo = utils.getResumeCtx(this.task, this.logger);
    if (cachedInfo == null) {
      const crUri = new CrUri(this.task.dst);
      crUri.join(this.task.name);
      this.task.session = await createUploadSession(
        {
          uri: crUri.toString(),
          size: this.task.file.size,
          policy_id: this.task.policy.id,
          last_modified: this.task.file.lastModified,
          mime_type: this.task.file.type,
          entity_type: this.task.overwrite ? "version" : undefined,
          encryption_supported:
            this.task.policy.encryption && "crypto" in window ? [EncryptionCipher.aes256ctr] : undefined,
        },
        this.cancelToken.token,
      );
      this.logger.info("Upload session created:", this.task.session);
    } else {
      this.task.session = cachedInfo.session;
      this.task.resumed = true;
      this.task.chunkProgress = cachedInfo.chunkProgress;
      this.logger.info("Resume upload from cached ctx:", cachedInfo);
    }

    if (this.task.session?.encrypt_metadata && !this.task.policy?.relay) {
      // Check browser support for encryption
      if (!("crypto" in window)) {
        this.logger.error("Encryption is not supported in this browser");
        this.setError(new Error("Web Crypto API is not supported in this browser"));
        return;
      }

      const encryptedBlob = new EncryptedBlob(this.task.file, this.task.session?.encrypt_metadata);
      this.task.blob = encryptedBlob;
    } else {
      this.task.blob = this.task.file;
    }

    this.transit(Status.processing);
    await this.upload();
    await this.afterUpload();
    utils.removeResumeCtx(this.task, this.logger);
    this.transit(Status.finished);
    this.logger.info("Upload task completed");
  };

  protected storedAlready = async (): Promise<boolean> => false;

  public abstract upload(): Promise<any>;
  protected async afterUpload(): Promise<any> {
    return;
  }

  public cancel = async () => {
    if (this.status === Status.finished) {
      return;
    }

    this.canceledByUser = true;
    this.waiting = false;
    this.outcomeOpen = false;
    this.cancelToken.cancel();
    rejectUpload(this.promiseId, "cancel");
    await this.cancelUploadSession();
    this.transit(Status.canceled);
  };

  public retry = (opt?: RetryOption) => {
    this.reset();
    if (opt?.overwrite) {
      this.task.overwrite = true;
    } else if (opt?.new_name) {
      this.task.name = opt.new_name;
    } else if (this.task.batch?.conflict == "none") {
      // Fylvo: tried again by the user: a taken name is asked about again.
      this.task.batch.conflict = undefined;
    }
    this.start();
  };

  // Fylvo: what the user chose for a name that is taken. False when that is not possible.
  public resolveConflict = (choice: ConflictChoice): boolean => {
    switch (choice) {
      case "replace":
        if (!this.replaceable) {
          return false;
        }
        this.retry({ overwrite: true });
        return true;
      case "keep_both": {
        const number = (this.task.nameNumber ?? 0) + 1;
        if (number > maxNameNumber) {
          return false;
        }
        const name = (this.task.originalName ??= this.task.name);
        this.task.nameNumber = number;
        // A numbered name that is there is taken as well, not replaced.
        this.task.overwrite = false;
        const dot = name.lastIndexOf(".");
        const end = dot > 0 ? dot : name.length;
        this.retry({ new_name: `${name.slice(0, end)} (${number})${name.slice(end)}` });
        return true;
      }
      case "skip":
        this.cancel();
        return true;
    }
  };

  // Fylvo: the server stayed out of reach.
  public stopWaiting = () => {
    this.waiting = false;
    this.error = new Error(this.error?.message);
    this.subscriber.onError(this.error);
  };

  protected reset = () => {
    this.canceledByUser = false;
    this.waiting = false;
    this.cancelToken = axios.CancelToken.source();
    this.progress = {
      total: {
        size: 0,
        loaded: 0,
        percent: 0,
      },
    };
  };

  protected setError(e: Error) {
    if (e instanceof CanceledError) {
      return;
    }
    // Fylvo: what could not be aborted failed after the cancel: nothing is tried again, and a session made
    // meanwhile goes.
    if (this.canceledByUser) {
      this.cancelUploadSession();
      return;
    }

    const network = isNetworkError(e);
    const resumable =
      resumePolicy.includes(this.task.policy.type) && (network || (e instanceof UploaderError && e.Retryable()));
    if (this.outcomeOpen) {
      this.logger.info("The outcome is not known yet, the upload session stays");
    } else if (!resumable) {
      this.logger.warn("Non-resume error occurs, clean resume ctx cache");
      this.cancelUploadSession();
    } else if (network && this.task.session && (this.task.policy.chunk_concurrency ?? 1) > 1) {
      // Fylvo: with several chunks at once, one can look sent without having arrived: all again,
      // in the same session.
      this.task.chunkProgress.forEach((c) => (c.loaded = 0));
      utils.setResumeCtx(this.task, this.logger);
    }

    this.status = Status.error;
    this.error = e;
    this.waiting = network && (resumable || inConnectedStorage(this.task.dst) || !this.task.session);
    this.subscriber.onError(e);
    this.manager.taskFailed(this);
  }

  protected cancelUploadSession = (): Promise<void> => {
    return new Promise<void>((resolve) => {
      utils.removeResumeCtx(this.task, this.logger);
      if (this.task.session) {
        setTimeout(() => {
          deleteUploadSession(this.task.session!?.session_id, this.task.session!?.uri)
            .catch((e) => {
              this.logger.warn("Failed to cancel upload session: ", e);
            })
            .finally(() => {
              resolve();
            });
        }, deleteUploadSessionDelay);
      } else {
        resolve();
      }
    });
  };

  protected transit(status: Status) {
    this.status = status;
    if (status === Status.finished) {
      this.manager.networkWorks();
    }
    if (this.promiseId && status === Status.finished) {
      const promise = uploadPromisePool[this.promiseId];
      delete uploadPromisePool[this.promiseId];
      this.promiseId = undefined;
      if (promise) {
        switch (status) {
          case Status.finished:
            promise.resolve(this.task);
            break;
          default:
            promise.reject(this.error);
            break;
        }
      }
    }
    this.subscriber.onTransition(status);
  }

  public getProgressInfoItem(loaded: number, size: number, fromCache?: boolean): ProgressCompose {
    return {
      size,
      loaded,
      percent: (loaded / size) * 100,
      ...(fromCache == null ? {} : { fromCache }),
    };
  }

  public key(): string {
    return utils.getResumeCtxKey(this.task);
  }
}
