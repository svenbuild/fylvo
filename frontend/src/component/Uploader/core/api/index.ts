import { CancelToken } from "axios";
import {
  sendCreateUploadSession,
  sendDeleteUploadSession,
  sendOneDriveCompleteUpload,
  sendS3LikeCompleteUpload,
  sendUploadChunk,
} from "../../../../api/api.ts";
import { UploadCredential, UploadSessionRequest } from "../../../../api/explorer.ts";
import { AppError } from "../../../../api/request.ts";
import { store } from "../../../../redux/store.ts";
import {
  CreateUploadSessionError,
  DeleteUploadSessionError,
  HTTPError,
  isNetworkError,
  LocalChunkUploadError,
  OneDriveChunkError,
  OneDriveFinishUploadError,
  S3LikeChunkError,
  S3LikeFinishUploadError,
  S3LikeUploadCallbackError,
  SlaveChunkUploadError,
} from "../errors";
import { OneDriveChunkResponse, S3Part } from "../types";
import { Progress } from "../uploader/base";
import { ChunkInfo, ChunkProgress } from "../uploader/chunk";
import { EncryptedBlob } from "../uploader/encrypt/blob.ts";
import { OBJtoXML, request } from "../utils";

export async function createUploadSession(req: UploadSessionRequest, _cancel: CancelToken): Promise<UploadCredential> {
  try {
    return await store.dispatch(sendCreateUploadSession(req));
  } catch (e) {
    if (e instanceof AppError) {
      throw new CreateUploadSessionError(e.response);
    }

    throw e;
  }
}

export async function deleteUploadSession(id: string, uri: string): Promise<any> {
  try {
    return await store.dispatch(sendDeleteUploadSession({ id, uri }));
  } catch (e) {
    if (e instanceof AppError) {
      throw new DeleteUploadSessionError(e.response);
    }

    throw e;
  }
}

export async function localUploadChunk(
  sessionID: string,
  chunk: ChunkInfo,
  onProgress: (p: Progress) => void,
  cancel: CancelToken,
): Promise<any> {
  try {
    return await store.dispatch(
      sendUploadChunk(sessionID, chunk.chunk, chunk.index, cancel, (progressEvent) => {
        onProgress({
          loaded: progressEvent.loaded,
          total: progressEvent.total,
        });
      }),
    );
  } catch (e) {
    if (e instanceof AppError) {
      throw new LocalChunkUploadError(e.response, chunk.index);
    }

    throw e;
  }
}

export async function slaveUploadChunk(
  url: string,
  credential: string,
  chunk: ChunkInfo,
  onProgress: (p: Progress) => void,
  cancel: CancelToken,
): Promise<any> {
  const streaming = chunk.chunk instanceof EncryptedBlob;
  const res = await request<any>(`${url}?chunk=${chunk.index}`, {
    method: "post",
    adapter: streaming ? "fetch" : "xhr",
    headers: {
      "content-type": "application/octet-stream",
      Authorization: credential,
      ...(streaming && { "X-Expected-Entity-Length": chunk.chunk.size?.toString() ?? "0" }),
    },
    data: streaming ? chunk.chunk.stream() : chunk.chunk,
    onUploadProgress: (progressEvent) => {
      onProgress({
        loaded: progressEvent.loaded,
        total: progressEvent.total,
      });
    },
    cancelToken: cancel,
  });

  if (res.data.code != 0) {
    throw new SlaveChunkUploadError(res.data, chunk.index);
  }

  return res.data.data;
}

export async function oneDriveUploadChunk(
  url: string,
  range: string, // if range is empty, this will be an request to query the session status
  chunk: ChunkInfo,
  onProgress: (p: Progress) => void,
  cancel: CancelToken,
): Promise<OneDriveChunkResponse> {
  const streaming = chunk.chunk instanceof EncryptedBlob;
  const res = await request<OneDriveChunkResponse>(url, {
    method: range === "" ? "get" : "put",
    adapter: streaming ? "fetch" : "xhr",
    headers: {
      "content-type": "application/octet-stream",
      ...(streaming && { "Content-Length": chunk.chunk.size?.toString() ?? "0" }),
      ...(range !== "" && { "content-range": range }),
    },
    data: streaming ? chunk.chunk.stream() : chunk.chunk,
    onUploadProgress: (progressEvent) => {
      onProgress({
        loaded: progressEvent.loaded,
        total: progressEvent.total,
      });
    },
    cancelToken: cancel,
  }).catch((e) => {
    if (e instanceof HTTPError && e.response && !isNetworkError(e)) {
      throw new OneDriveChunkError(e.response.data);
    }

    throw e;
  });

  return res.data;
}

export async function finishOneDriveUpload(sessionID: string, sessionKey: string): Promise<any> {
  try {
    return await store.dispatch(sendOneDriveCompleteUpload(sessionID, sessionKey));
  } catch (e) {
    if (e instanceof AppError) {
      throw new OneDriveFinishUploadError(e.response);
    }

    throw e;
  }
}

export async function s3LikeUploadChunk(
  url: string,
  chunk: ChunkInfo,
  onProgress: (p: Progress) => void,
  cancel: CancelToken,
): Promise<string> {
  const streaming = chunk.chunk instanceof EncryptedBlob;
  const res = await request<string>(url, {
    method: "put",
    adapter: streaming ? "fetch" : "xhr",
    headers: {
      "content-type": "application/octet-stream",
    },
    data: streaming ? chunk.chunk.stream() : chunk.chunk,
    onUploadProgress: (progressEvent) => {
      onProgress({
        loaded: progressEvent.loaded,
        total: progressEvent.total,
      });
    },
    cancelToken: cancel,
    responseType: "document",
    transformResponse: undefined,
  }).catch((e) => {
    if (e instanceof HTTPError && e.response && !isNetworkError(e)) {
      throw new S3LikeChunkError(e.response.data);
    }

    throw e;
  });

  return res.headers["etag"];
}

export async function s3LikeFinishUpload(
  url: string,
  chunks: ChunkProgress[],
  cancel: CancelToken,
): Promise<any> {
  const body = encodePartsXML(chunks);
  const res = await request<any>(url, {
    method: "post",
    cancelToken: cancel,
    responseType: "document",
    transformResponse: undefined,
    data: body,
    headers: {
      "content-type": "application/octet-stream",
    },
    validateStatus: function (status) {
      return status == 200;
    },
  }).catch((e) => {
    if (e instanceof HTTPError && e.response && !isNetworkError(e)) {
      throw new S3LikeFinishUploadError(e.response.data);
    }

    throw e;
  });

  return res.data;
}

export async function s3LikeUploadCallback(sessionID: string, sessionKey: string, policyType: string): Promise<any> {
  try {
    return await store.dispatch(sendS3LikeCompleteUpload(policyType, sessionID, sessionKey));
  } catch (e) {
    if (e instanceof AppError) {
      throw new S3LikeUploadCallbackError(e.response);
    }

    throw e;
  }
}

const encodePartsXML = (chunks: ChunkProgress[]): string => {
  let body = "";
  body += "<CompleteMultipartUpload>";
  chunks.forEach((chunk) => {
    body += "<Part>";
    const part: S3Part = {
      PartNumber: chunk.index + 1,
      ETag: chunk.etag!,
    };
    body += OBJtoXML(part);
    body += "</Part>";
  });
  body += "</CompleteMultipartUpload>";
  return body;
};
