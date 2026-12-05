import axios, { AxiosRequestConfig } from "axios";
import { HTTPError, isUnreachable, TransformResponseError } from "../errors";

export const { CancelToken } = axios;

const baseConfig = {
  transformResponse: [
    (response: any, _headers: unknown, status?: number) => {
      try {
        return JSON.parse(response);
      } catch (e) {
        // Fylvo: the page of a proxy that does not reach the server, see isNetworkError.
        if (isUnreachable(status)) {
          return response;
        }
        throw new TransformResponseError(response, e as Error);
      }
    },
  ],
};

export function request<T = any>(url: string, config?: AxiosRequestConfig) {
  return axios.request<T>({ ...baseConfig, ...config, url }).catch((err) => {
    if (axios.isCancel(err)) {
      throw err;
    }

    if (err instanceof TransformResponseError) {
      throw err;
    }

    throw new HTTPError(err, url);
  });
}
