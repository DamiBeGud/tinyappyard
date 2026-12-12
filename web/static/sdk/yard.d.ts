export type JSONValue = null | boolean | number | string | JSONValue[] | { [key: string]: JSONValue };
export type JSONObject = { [key: string]: JSONValue };

export interface Page<T> {
  page: number;
  perPage: number;
  items: T[];
}
export interface PageOptions { page?: number; perPage?: number }
export interface QueryOptions extends PageOptions {
  filter?: Record<string, null | boolean | number | string>;
  sort?: string;
}
export interface Document<T extends JSONObject = JSONObject> {
  id: string;
  data: T;
  created: string;
  updated: string;
}
export interface FileItem {
  id: string;
  name: string;
  contentType: string;
  size: number;
  created: string;
}
export interface KeyValue<T extends JSONValue = JSONValue> { key: string; value: T }
export class YardError extends Error {
  status: number;
  code: string;
  constructor(status: number, code: string, message: string);
}
export interface Collection<T extends JSONObject = JSONObject> {
  get(options?: QueryOptions): Promise<Page<Document<T>>>;
  add(data: T): Promise<Document<T>>;
  find(id: string): Promise<Document<T>>;
  update(id: string, data: Partial<T>): Promise<Document<T>>;
  delete(id: string): Promise<void>;
}
export const yard: {
  session(): Promise<{ appId: string; userId: string; authenticated: true }>;
  kv: {
    list(options?: PageOptions): Promise<Page<KeyValue>>;
    get<T extends JSONValue = JSONValue>(key: string): Promise<T>;
    set<T extends JSONValue>(key: string, value: T): Promise<KeyValue<T>>;
    delete(key: string): Promise<void>;
  };
  db: {
    collections(options?: PageOptions): Promise<Page<string>>;
    collection<T extends JSONObject = JSONObject>(name: string): Collection<T>;
  };
  storage: {
    list(options?: PageOptions): Promise<Page<FileItem>>;
    upload(file: File): Promise<FileItem>;
    getUrl(id: string): string;
    delete(id: string): Promise<void>;
  };
  workers: {
    call<T extends JSONValue = JSONValue>(name: string, input?: JSONValue): Promise<T>;
  };
};
