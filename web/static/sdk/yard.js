const base = '/_platform/v1';
const segment = value => encodeURIComponent(value);

function query(options) {
  const params = new URLSearchParams();
  for (const [key, value] of Object.entries(options || {})) {
    if (value !== undefined) {
      params.set(key, key === 'filter' ? JSON.stringify(value) : String(value));
    }
  }
  const result = params.toString();
  return result ? `?${result}` : '';
}

export class YardError extends Error {
  constructor(status, code, message) {
    super(message);
    this.name = 'YardError';
    this.status = status;
    this.code = code;
  }
}

async function request(path, { method = 'GET', body, json = false } = {}) {
  const headers = {};
  if (method !== 'GET' && method !== 'HEAD') {
    const token = await request('/csrf-token');
    headers['X-CSRF-Token'] = token.csrfToken;
  }
  if (json) {
    headers['Content-Type'] = 'application/json';
    body = JSON.stringify(body);
  }
  const response = await fetch(base + path, {
    method, headers, body, credentials: 'same-origin',
  });
  if (!response.ok) {
    let error;
    try {
      error = (await response.json()).error;
    } catch {
      // A proxy can return a non-JSON error.
    }
    throw new YardError(
      response.status,
      error?.code || 'http_error',
      error?.message || `Request failed (${response.status})`,
    );
  }
  if (response.status === 204) return;
  return response.json();
}

export const yard = {
  session: () => request('/session'),
  kv: {
    list: options => request('/kv' + query(options)),
    get: async key => (await request('/kv/' + segment(key))).value,
    set: (key, value) => request('/kv/' + segment(key), {
      method: 'PUT', body: { value }, json: true,
    }),
    delete: key => request('/kv/' + segment(key), { method: 'DELETE' }),
  },
  db: {
    collections: options => request('/collections' + query(options)),
    collection: name => {
      const path = '/collections/' + segment(name);
      return {
        get: options => request(path + query(options)),
        add: data => request(path, { method: 'POST', body: data, json: true }),
        find: id => request(path + '/' + segment(id)),
        update: (id, data) => request(path + '/' + segment(id), {
          method: 'PATCH', body: data, json: true,
        }),
        delete: id => request(path + '/' + segment(id), { method: 'DELETE' }),
      };
    },
  },
  storage: {
    list: options => request('/files' + query(options)),
    upload: file => {
      const body = new FormData();
      body.append('file', file);
      return request('/files', { method: 'POST', body });
    },
    getUrl: id => base + '/files/' + segment(id),
    delete: id => request('/files/' + segment(id), { method: 'DELETE' }),
  },
  workers: {
    call: async (name, input = null) => {
      const response = await request('/workers/' + segment(name), {
        method: 'POST', body: input, json: true,
      });
      return response.result;
    },
  },
};
