import { ConflictChoice, PolicyType, StoragePolicy } from "../../../api/explorer.ts";
import { defaultPath } from "../../../hooks/useNavigation.tsx";
import { uploadTargetOf } from "../../FileManager/Dnd/uploadTargets.ts";
import { getFileInfo } from "../../../api/api.ts";
import { store } from "../../../redux/store.ts";
import SessionManager from "../../../session";
import { isCaseConflict, isConflict, UnknownPolicyError, UploaderError, UploaderErrorName } from "./errors";
import Logger, { LogLevel } from "./logger";
import { Task, TaskType, UploadBatch } from "./types";
import Base, { MessageColor, Status } from "./uploader/base";
import COS from "./uploader/cos";
import KS3 from "./uploader/ks3";
import Local from "./uploader/local";
import OBS from "./uploader/obs.ts";
import OneDrive from "./uploader/onedrive";
import OSS from "./uploader/oss";
import ResumeHint from "./uploader/placeholder";
import Qiniu from "./uploader/qiniu";
import Remote from "./uploader/remote";
import S3 from "./uploader/s3";
import Upyun from "./uploader/upyun";
import {
  cleanupResumeCtx,
  getAllFileEntries,
  getDirectoryUploadDst,
  getFileInput,
  isFileDrop,
  listResumeCtx,
} from "./utils";
import { Pool } from "./utils/pool";
import i18next from "i18next";
import { inConnectedStorage } from "../../../api/connected.ts";

export interface Option {
  logLevel: LogLevel;
  concurrentLimit: number;
  overwrite?: boolean;
  dropZone: HTMLElement | null;
  // Fylvo: files are dragged over a place that takes them, or no longer.
  onDragging: (dragging: boolean) => void;
  // Fylvo: whether files dropped now are taken: by a folder under the pointer, or by the open folder.
  acceptDrop: (onFolder: boolean) => boolean;
  // Fylvo: the folder at this address as a destination, when the user may upload there.
  onDropTarget: (uri: string) => Promise<UploadTarget | undefined>;
  // Fylvo: asks once for all these taken names. Rejects when the question is closed.
  onConflict: (names: string[], canReplace: boolean) => Promise<ConflictChoice>;
  onSkipped: (uploader: Base) => void;
  // Fylvo: uploads that failed and are not tried again by themselves.
  onFailed: (uploaders: Base[]) => void;
  onToast: (type: MessageColor, msg: string) => void;
  onPoolEmpty?: () => void;
  onProactiveFileAdded?: (uploaders: Base[]) => void;
}

// Fylvo: where files are uploaded to.
export interface UploadTarget {
  path: string;
  policy?: StoragePolicy;
  canReplace: boolean;
  // The account that chose it (SessionManager.accountId).
  account: string;
}

// Fylvo: no "dragover" for this long means the pointer has left the window.
const dragOverPause = 600;
// Fylvo: how often and how long apart waiting uploads are tried again while the browser is online.
const firstNetworkWait = 5000;
const longestNetworkWait = 60000;
const maxNetworkTries = 30;

export enum SelectType {
  File,
  Directory,
}

export default class UploadManager {
  public logger: Logger;
  public pool: Pool;
  public overwrite?: boolean;
  private static id = 0;
  private policy?: StoragePolicy;
  private canReplace = false;
  private dragTimer?: ReturnType<typeof setTimeout>;
  // Fylvo: uploads that wait for the server to be reachable again.
  private waiting = new Set<Base>();
  private networkTimer?: ReturnType<typeof setTimeout>;
  private networkTries = 0;
  // Fylvo: failed uploads not reported yet, and uploads whose name is taken by what was added at once.
  private failed: Base[] = [];
  private failedTimer?: ReturnType<typeof setTimeout>;
  private conflicts = new Map<UploadBatch, Base[]>();
  private asking = Promise.resolve();
  private destroyed = false;
  private fileInput: HTMLInputElement;
  private directoryInput: HTMLInputElement;
  private id = ++UploadManager.id;
  // used for proactive upload (drop, paste)
  private currentPath?: string;
  private options: Option;

  constructor(private o: Option) {
    this.logger = new Logger(o.logLevel, "MANAGER");
    this.logger.info(`Initialized with log level: ${o.logLevel}`);

    this.pool = new Pool(o.concurrentLimit, o.onPoolEmpty);
    this.fileInput = getFileInput(this.id, false);
    this.directoryInput = getFileInput(this.id, true);
    this.overwrite = o.overwrite;
    this.options = o;

    if (o.dropZone) {
      this.logger.info(`Drag and drop container set to:`, o.dropZone);
      o.dropZone.addEventListener("dragover", this.dragOver);
      o.dropZone.addEventListener("drop", this.onFileDroppedIn);
    }

    window.addEventListener("beforeunload", this.beforeLeave);
    window.addEventListener("online", this.online);
  }

  destroy() {
    if (this.options.dropZone) {
      this.options.dropZone.removeEventListener("dragover", this.dragOver);
      this.options.dropZone.removeEventListener("drop", this.onFileDroppedIn);
    }
    // Fylvo: nothing is tried again, asked or told by itself any more. What is running goes on.
    this.destroyed = true;
    window.removeEventListener("online", this.online);
    clearTimeout(this.networkTimer);
    clearTimeout(this.failedTimer);
    clearTimeout(this.dragTimer);
    this.waiting.clear();
    this.failed = [];
    this.conflicts.clear();
  }

  // Fylvo: the open folder, as it is now.
  private target = (dst = this.currentPath ?? defaultPath): UploadTarget => ({
    path: dst,
    policy: this.policy,
    canReplace: this.canReplace,
    account: SessionManager.accountId(),
  });

  beforeLeave = (e: BeforeUnloadEvent) => {
    if (this.pool.processing.length == 0 && ![...this.waiting].some((u) => u.waiting)) {
      return;
    }
    var confirmationMessage =
      "It looks like you have been editing something. " + "If you leave before saving, your changes will be lost.";

    (e || window.event).returnValue = confirmationMessage; //Gecko + IE
    return confirmationMessage; //Gecko + Webkit, Safari, Chrome etc.
  };

  changeConcurrentLimit = (newLimit: number) => {
    this.pool.limit = newLimit;
  };

  dispatchUploader(task: Task): Base {
    if (task.type == TaskType.resumeHint) {
      return new ResumeHint(task, this);
    }

    if (task.policy.relay) {
      this.logger.info("Upload relay is enabled, cast to local uploader.");
      return new Local(task, this);
    }

    switch (task.policy.type) {
      case PolicyType.local:
        return new Local(task, this);
      case PolicyType.remote:
        return new Remote(task, this);
      case PolicyType.onedrive:
        return new OneDrive(task, this);
      case PolicyType.oss:
        return new OSS(task, this);
      case PolicyType.qiniu:
        return new Qiniu(task, this);
      case PolicyType.cos:
        return new COS(task, this);
      case PolicyType.upyun:
        return new Upyun(task, this);
      case PolicyType.s3:
        return new S3(task, this);
      case PolicyType.ks3:
        return new KS3(task, this);
      case PolicyType.obs:
        return new OBS(task, this);
      default:
        throw new UnknownPolicyError("Unknown policy type.", task.policy);
    }
  }

  // Set the current storage policy
  public setPolicy(p?: StoragePolicy, path?: string, canReplace = false) {
    this.policy = p;
    this.canReplace = canReplace;
    this.currentPath = path;
    this.logger.info(`Switching path to:`, path);
    if (p == undefined) {
      this.logger.info(`Currently no policy selected`);
      return;
    }

    this.logger.info(`Switching policy to:`, p);

    if (p.allowed_suffix != undefined && p.allowed_suffix.length > 0) {
      const acceptVal = p.allowed_suffix
        .map((v) => {
          return "." + v;
        })
        .join(",");
      this.logger.info(`Set allowed file suffix to ${acceptVal}`);
      this.fileInput.setAttribute("accept", acceptVal);
    } else {
      this.logger.info(`Set allowed file suffix to *`);
      this.fileInput.removeAttribute("accept");
    }
  }

  // Select files
  public select = (dst: string, type = SelectType.File): Promise<Base[]> => {
    return new Promise<Base[]>((resolve, reject) => {
      if (this.policy == undefined) {
        this.logger.warn(`Calling file selector while no policy is set`);
        throw new UploaderError(UploaderErrorName.NoPolicySelected, "No policy selected.");
      }

      const target = this.target(dst);
      this.fileInput.onchange = (ev: Event) => this.addFiles(ev, target, resolve, reject);
      this.directoryInput.onchange = (ev: Event) => this.addFiles(ev, target, resolve, reject);
      this.fileInput.value = "";
      this.directoryInput.value = "";
      type == SelectType.File ? this.fileInput.click() : this.directoryInput.click();
    });
  };

  public resumeTasks = (): Base[] => {
    const tasks = listResumeCtx(this.logger);
    if (tasks.length > 0) {
      this.logger.info(`Resumed ${tasks.length} unfinished task(s) from local storage:`, tasks);
    }
    return tasks
      .filter((t) => t.chunkProgress.length > 0 && t.chunkProgress[0].loaded > 0)
      .map((t) => this.dispatchUploader({ ...t, type: TaskType.resumeHint }));
  };

  public cleanupSessions = () => {
    cleanupResumeCtx(this.logger);
  };

  public addRawFiles = async (
    files: File[],
    getName?: (file: File) => string,
    promiseIds?: string[],
    target = this.currentPath ? this.target() : undefined,
  ): Promise<Base[] | undefined> => {
    if (!target) {
      return undefined;
    }
    const uploaders = await new Promise<Base[]>((resolve, reject) =>
      this.addFiles(files, target, resolve, reject, getName),
    );
    if (uploaders.length == 0) {
      return undefined;
    }
    if (promiseIds) {
      uploaders.forEach((u, i) => {
        if (promiseIds[i]) {
          u.promiseId = promiseIds[i];
        }
      });
    }
    this.o.onProactiveFileAdded && this.o.onProactiveFileAdded(uploaders);
  };

  // Fylvo: an upload failed. Out of reach: it waits and is tried again. A taken name: asked once for
  // all files added together. Anything else is reported when nothing is running any more.
  public taskFailed = async (uploader: Base) => {
    if (this.destroyed || uploader.foreign) {
      return;
    }
    if (uploader.waiting) {
      try {
        // A file that is gone or changed on the device looks like a lost connection, too.
        await uploader.task.file.slice(0, 1).arrayBuffer();
        if (this.destroyed) {
          return;
        }
        this.waiting.add(uploader);
        this.scheduleNetworkTry();
        return;
      } catch (e) {
        uploader.stopWaiting();
      }
    }
    const batch = uploader.task.batch;
    if (
      batch &&
      isConflict(uploader.error) &&
      !inConnectedStorage(uploader.task.dst) &&
      (await this.folderThere(uploader, batch))
    ) {
      this.conflict(uploader, batch);
      return;
    }
    this.report(uploader);
  };

  // Another spelling of a folder of the upload is answered as another spelling of the file: that one no
  // other name of the file helps.
  private folderThere = async ({ task, error }: Base, batch: UploadBatch): Promise<boolean> => {
    if (!isCaseConflict(error) || task.dst == batch.dst) {
      return true;
    }
    try {
      await store.dispatch(getFileInfo({ uri: task.dst }, true));
      return true;
    } catch (e) {
      return false;
    }
  };

  public networkWorks = () => {
    this.networkTries = 0;
  };

  private online = () => {
    this.networkTries = 0;
    this.tryWaiting();
  };

  private scheduleNetworkTry = () => {
    if (this.destroyed) {
      return;
    }
    this.networkTimer ??= setTimeout(
      () => {
        if (navigator.onLine) {
          this.networkTries++;
          this.tryWaiting();
        } else {
          this.networkTimer = undefined;
          this.scheduleNetworkTry();
        }
      },
      Math.min(firstNetworkWait * 2 ** this.networkTries, longestNetworkWait),
    );
  };

  private tryWaiting = () => {
    clearTimeout(this.networkTimer);
    this.networkTimer = undefined;
    // Not those cancelled or tried by the user meanwhile.
    const uploaders = [...this.waiting].filter((u) => u.waiting && u.status === Status.error);
    this.waiting.clear();
    const giveUp = this.networkTries > maxNetworkTries;
    if (giveUp) {
      this.networkTries = 0;
    }
    uploaders.forEach((u) => {
      if (giveUp) {
        u.stopWaiting();
        this.report(u);
      } else {
        u.retry();
      }
    });
  };

  private report = (uploader: Base) => {
    if (this.destroyed) {
      return;
    }
    this.failed.push(uploader);
    const show = () => {
      this.failedTimer = undefined;
      if (this.pool.queue.length + this.pool.processing.length > 0) {
        this.failedTimer = setTimeout(show, 1000);
        return;
      }
      const failed = this.failed.filter((u) => u.status === Status.error && !u.waiting);
      this.failed = [];
      if (failed.length > 0) {
        this.options.onFailed(failed);
      }
    };
    this.failedTimer ??= setTimeout(show, 1000);
  };

  private conflict = (uploader: Base, batch: UploadBatch) => {
    if (batch.conflict) {
      this.resolveConflict(uploader, batch.conflict);
      return;
    }
    const others = this.conflicts.get(batch);
    if (others) {
      others.push(uploader);
      return;
    }
    this.conflicts.set(batch, [uploader]);
    this.asking = this.asking.then(async () => {
      // The other files of the same upload answer at about the same time.
      await new Promise((resolve) => setTimeout(resolve, 300));
      // From here on a question is about these only; what comes meanwhile is asked about after it.
      const uploaders = (this.conflicts.get(batch) ?? []).filter((u) => u.status === Status.error);
      this.conflicts.delete(batch);
      const [replaceable, others] = [true, false].map((can) => uploaders.filter((u) => u.replaceable == can));
      await this.askAbout(batch, replaceable, true);
      await this.askAbout(batch, others, false);
    });
  };

  private askAbout = async (batch: UploadBatch, uploaders: Base[], canReplace: boolean) => {
    if (uploaders.length == 0 || this.destroyed) {
      return;
    }
    let choice: ConflictChoice | "none" | undefined = batch.conflict;
    if (!choice) {
      choice = await this.options
        .onConflict(
          uploaders.map((u) => u.task.name),
          canReplace,
        )
        .catch(() => "none" as const);
      if (choice != "replace") {
        batch.conflict = choice;
      }
    }
    uploaders.forEach((u) => this.resolveConflict(u, choice ?? "none"));
  };

  private resolveConflict = (uploader: Base, choice: ConflictChoice | "none") => {
    // Not those cancelled or tried again meanwhile, and nothing when the question was closed.
    if (choice == "none" || uploader.status !== Status.error || this.destroyed || uploader.foreign) {
      return;
    }
    if (!uploader.resolveConflict(choice)) {
      this.report(uploader);
    } else if (choice == "skip") {
      this.options.onSkipped(uploader);
    }
  };

  private dragOver = (e: DragEvent) => {
    if (!isFileDrop(e) || !this.currentPath) {
      return;
    }
    e.preventDefault();
    clearTimeout(this.dragTimer);
    this.dragTimer = setTimeout(() => this.options.onDragging(false), dragOverPause);
    this.options.onDragging(this.options.acceptDrop(!!uploadTargetOf(e.target)));
  };

  private addFiles = (
    ev: Event | File[],
    { path: dst, policy, canReplace, account }: UploadTarget,
    resolve: (value: Base[] | PromiseLike<Base[]>) => void,
    reject: (reason?: any) => void,
    getName?: (file: File) => string,
  ) => {
    // Fylvo: another account signed in meanwhile.
    if (account !== SessionManager.accountId()) {
      resolve([]);
      return;
    }
    let files: File[] = [];
    if (ev instanceof Event) {
      const target = ev.target as HTMLInputElement;
      if (!ev || !target || !target.files) return;
      if (target.files.length > 0) {
        files = Array.from(target.files);
      }
    } else {
      files = ev as File[];
    }

    // Fylvo: an upload into a connected storage does not create folders, so files of a
    // dropped folder are left out there.
    if (inConnectedStorage(dst)) {
      const inFolder = (file: File & { fsPath?: string }) =>
        (file.webkitRelativePath || file.fsPath || "").replace(/^\//, "").includes("/");
      const plain = files.filter((file) => !inFolder(file));
      if (plain.length < files.length) {
        this.o.onToast("warning", i18next.t("application:connected.noFolderUpload"));
      }
      files = plain;
      if (files.length == 0) {
        resolve([]);
        return;
      }
    }

    if (files.length > 0) {
      let uploaders: Base[] = [];
      const batch: UploadBatch = { canReplace, dst };
      try {
        uploaders = files.map((file): Base => {
          return this.dispatchUploader({
            type: TaskType.file,
            policy: policy as StoragePolicy,
            account,
            dst: getDirectoryUploadDst(dst, file),
            file: file,
            size: file.size,
            // Fylvo: in a connected storage an upload never replaces a file by itself.
            overwrite: this.overwrite && !inConnectedStorage(dst),
            name: getName ? getName(file) : file.name,
            chunkProgress: [],
            resumed: false,
            batch,
          });
        });
        resolve(uploaders);
      } catch (e) {
        reject(e);
      }
    }
  };

  private onFileDroppedIn = async (e: DragEvent) => {
    if (!this.currentPath) {
      return;
    }
    const containFile = e.dataTransfer && e.dataTransfer.types.includes("Files");
    if (containFile) {
      e.preventDefault();
      clearTimeout(this.dragTimer);
      this.o.onDragging(false);
      // Fylvo: files go into the folder they are dropped on, otherwise into the open one.
      const folder = uploadTargetOf(e.target);
      if (!this.o.acceptDrop(!!folder)) {
        return;
      }
      let target: UploadTarget | undefined = this.target();
      const { account } = target;
      const reading = getAllFileEntries(e.dataTransfer!.items);
      if (folder && folder != this.currentPath) {
        target = await this.o.onDropTarget(folder);
        if (!target) {
          return;
        }
      }
      const dst = { ...target, account };
      const items = await reading;
      const uploaders = await new Promise<Base[]>((resolve, reject) => this.addFiles(items, dst, resolve, reject));
      // Fylvo: nothing left to upload (only folders into a connected storage).
      if (uploaders.length == 0) {
        return;
      }
      this.o.onProactiveFileAdded && this.o.onProactiveFileAdded(uploaders);
    }
  };
}
