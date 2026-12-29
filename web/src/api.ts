export type Dict = Record<string, unknown>;
export interface Meta { generation?: string; db_revision?: number; instance_id?: string; committed?: boolean | null; index_state?: string; truncated?: boolean; [key: string]: unknown }
export interface Envelope<T = unknown> { schema_version: number; ok: boolean; data: T; meta: Meta; warnings?: string[]; error?: { code: string; message: string; details?: unknown; stage?: string } }
export interface Evidence extends Dict { source?: string; path?: string; title?: string; field?: string; recorded_at?: string }
export interface Entity extends Dict { id: string; kind: string; name: string; project?: string; environment?: string; scope?: string; owner?: string; addresses?: string[]; aliases?: string[]; tags?: string[]; status?: string; runtime_state?: string; verification?: string; protocol?: string; port?: number; uri?: string; revision: number; attributes?: Dict; evidence?: Evidence[]; last_verified_at?: string }
export interface Relation extends Dict { id: string; kind: string; from_id: string; to_id: string; qualifier?: string; status?: string; verification?: string; revision: number; attributes?: Dict; evidence?: Evidence[] }
export interface GraphData { nodes: Entity[]; edges: Relation[]; groups?: Dict[]; aggregate_edges?: Dict[]; truncated?: boolean; [key: string]: unknown }
export interface Session { principal: { id: string; role: string; admin?: boolean }; csrf_token: string; expires_at?: string }

let csrf = '';
export function setCSRF(value: string) { csrf = value; }
export class APIError extends Error {
  constructor(public result: Envelope, public status = 0) { super(result.error?.message || '请求未成功'); }
}
export async function request<T = unknown>(path: string, options: { method?: string; body?: unknown; headers?: Record<string, string>; signal?: AbortSignal } = {}): Promise<Envelope<T>> {
  const method = options.method || 'GET';
  const readPost = path.startsWith('/search/') || path.startsWith('/graph/') || path.startsWith('/views/') || path === '/changes/preview' || (options.body && typeof options.body === 'object' && (options.body as Dict).dry_run === true);
  const mutating = method !== 'GET' && !readPost && !path.startsWith('/auth/');
  const headers: Record<string, string> = { Accept: 'application/json', ...options.headers };
  if (options.body !== undefined) headers['Content-Type'] = 'application/json';
  if (csrf && method !== 'GET') headers['X-CSRF-Token'] = csrf;
  let response: Response;
  try {
    response = await fetch(`/api/v1${path}`, { method, headers, body: options.body === undefined ? undefined : JSON.stringify(options.body), credentials: 'same-origin', signal: options.signal });
  } catch (error) {
    if (options.signal?.aborted) throw error;
    throw new APIError({ schema_version: 1, ok: false, data: null, meta: { committed: mutating ? null : false }, error: { code: mutating ? 'OUTCOME_UNKNOWN' : 'CONNECTION_ERROR', message: mutating ? '连接中断，提交结果待核对。请使用原请求编号查询回执。' : '无法连接服务，请确认服务仍在运行。' } });
  }
  let result: Envelope<T>;
  try { result = await response.json(); } catch {
    throw new APIError({ schema_version: 1, ok: false, data: null, meta: { committed: mutating ? null : false }, error: { code: 'INVALID_RESPONSE', message: '服务响应不可识别，请核对服务地址。' } }, response.status);
  }
  if (!response.ok || !result.ok) throw new APIError(result, response.status);
  return result;
}
export const post = <T = unknown>(path: string, body: unknown, headers?: Record<string, string>) => request<T>(path, { method: 'POST', body, headers });
export function items<T>(data: unknown): T[] { if (Array.isArray(data)) return data as T[]; if (data && typeof data === 'object') { const d = data as Dict; return (Array.isArray(d.items) ? d.items : Array.isArray(d.entities) ? d.entities : []) as T[]; } return []; }
export function entity(data: unknown): Entity { const d = data as Dict; return ((d?.entity && typeof d.entity === 'object') ? d.entity : data) as Entity; }
export function graph(data: unknown): GraphData {
  const d = (data || {}) as Dict;
  return { ...d, nodes: (Array.isArray(d.nodes) ? d.nodes : Array.isArray(d.entities) ? d.entities : []).map(entity), edges: (Array.isArray(d.edges) ? d.edges : Array.isArray(d.relations) ? d.relations : []) as Relation[] };
}
export function errorText(error: unknown): string { return error instanceof Error ? error.message : '操作未完成'; }
export const KINDS = ['host', 'service', 'endpoint', 'domain', 'route', 'resource', 'account', 'document'];
export const KIND_NAMES: Record<string, string> = { host: '主机', service: '服务', endpoint: '入口', domain: '域名', route: '路由', resource: '资源', account: '账号', document: '文档' };
export const RELATIONS = ['runs_on', 'exposes', 'bound_to', 'routed_by', 'handled_by', 'forwards_to', 'resolves_to', 'depends_on', 'uses', 'belongs_to', 'documented_by', 'part_of', 'located_in', 'feeds_into'];
export const RELATION_NAMES: Record<string, string> = { runs_on: '部署于', exposes: '提供入口', bound_to: '绑定主机', routed_by: '使用路由', handled_by: '由其转发', forwards_to: '回源至', resolves_to: '解析至', depends_on: '依赖', uses: '使用', belongs_to: '归属账号', documented_by: '文档', part_of: '属于', located_in: '位于', feeds_into: '数据流向' };
export const STATUS_NAMES: Record<string, string> = { active: '活动', stopped: '已停止', deprecated: '已退役', unknown: '未知', documented: '文档记录', verified: '已核验', unverified: '未核验', conflicted: '待核对' };
export function pretty(value: unknown) { return JSON.stringify(value, null, 2); }
export function recordEvidence(value?: Entity | Relation): Evidence[] { if (Array.isArray(value?.evidence)) return value.evidence; try { const e = JSON.parse(String(value?.evidence_json || '[]')); return Array.isArray(e) ? e : []; } catch { return []; } }
