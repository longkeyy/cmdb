import { lazy, Suspense, useCallback, useEffect, useRef, useState } from 'react';
import { Alert, App as AntApp, AutoComplete, Badge, Button, Card, ConfigProvider, Descriptions, Divider, Drawer, Empty, Form, Input, List, Modal, Popover, Segmented, Select, Space, Spin, Switch, Table, Tabs, Tag, Tooltip, Typography } from 'antd';
import { AimOutlined, ApartmentOutlined, ArrowLeftOutlined, BranchesOutlined, CloseOutlined, CodeOutlined, DeleteOutlined, EditOutlined, ExpandOutlined, FilterOutlined, HistoryOutlined, LogoutOutlined, PlusOutlined, ReloadOutlined, SearchOutlined, TableOutlined } from '@ant-design/icons';
import MCPAccess from './MCPAccess';
import Editor, { EditorState, Intent } from './Editor';
import { APIError, Dict, Entity, entity, Envelope, errorText, graph, GraphData, items, KIND_NAMES, KINDS, Meta, post, pretty, recordEvidence, Relation, RELATION_NAMES, request, Session, setCSRF, STATUS_NAMES } from './api';

const EMPTY_GRAPH: GraphData = { nodes: [], edges: [] };
const AssetGraph = lazy(() => import('./Graph'));
interface ViewState { data: GraphData; selected?: Entity; meta: Meta; mode: string }
interface Pending { requestId: string; generation: string; revision?: number; intent: Intent }
function copyID() { return crypto.randomUUID(); }
function persistedReceipt(principalID: string): { requestId: string; generation: string } | undefined { try { return JSON.parse(sessionStorage.getItem(`cmdb-pending-request:${principalID}`) || 'null') || undefined; } catch { return undefined; } }

function StatusTags({ record }: { record: Entity | Relation }) {
  return <Space size={4} wrap><Tag color={record.status === 'deprecated' ? 'default' : record.status === 'stopped' ? 'orange' : 'blue'}>{STATUS_NAMES[record.status || 'unknown'] || record.status}</Tag><Tag color={record.verification === 'conflicted' ? 'red' : record.verification === 'verified' ? 'cyan' : 'default'}>{STATUS_NAMES[record.verification || 'unverified'] || record.verification}</Tag></Space>;
}
function JSONView({ value }: { value: unknown }) { return <pre className="json-view">{pretty(value)}</pre>; }

function Login({ onLogin }: { onLogin: (s: Session) => void }) {
  const [busy, setBusy] = useState(false), [error, setError] = useState('');
  const [oidc, setOidc] = useState(false);
  useEffect(() => {
    if (new URLSearchParams(location.search).get('oidc') === 'error') {
      setError('Authelia 登录未完成。请确认访问权限后重试，或使用本地凭据。');
      history.replaceState(null, '', location.pathname);
    }
    const controller = new AbortController();
    request<{ oidc: boolean }>('/auth/methods', { signal: controller.signal })
      .then(r => setOidc(r.data.oidc === true))
      .catch(() => setOidc(false));
    return () => controller.abort();
  }, []);
  const [form] = Form.useForm();
  async function login(v: { token: string }) {
    setBusy(true); setError('');
    try { const r = await post<Session>('/auth/login', { token: v.token }); form.resetFields(); setCSRF(r.data.csrf_token); onLogin(r.data); }
    catch (e) { setError(errorText(e)); } finally { setBusy(false); }
  }
  return <main className="login-page"><div className="login-brand"><div className="brand-symbol"><ApartmentOutlined /></div><Typography.Title>看清资产之间的连接。</Typography.Title><Typography.Paragraph>从主机到服务，从域名到入口。<br />一个可以查询、探索和维护的资产视图。</Typography.Paragraph><div className="login-orbit"><span>主机</span><span>服务</span><span>入口</span><span>资源</span></div></div><Card className="login-card">
    <Tag>CMDB</Tag>
    <Typography.Title level={2}>进入资产工作台</Typography.Title>
    {error && <Alert showIcon type="error" message={error} className="mb16" />}
    {oidc && <>
      <Button block type="primary" size="large" href="/api/v1/auth/oidc/login">使用 Authelia 登录</Button>
      <Divider plain>或使用本地凭据</Divider>
    </>}
    <Form layout="vertical" form={form} onFinish={v => void login(v)}>
      <Form.Item name="token" label="访问凭据" rules={[{ required: true, message: '请输入访问凭据' }]}>
        <Input.Password aria-label="访问凭据" size="large" autoComplete="off" placeholder="输入 reader 或 editor 令牌" />
      </Form.Item>
      <Button block type={oidc ? 'default' : 'primary'} htmlType="submit" size="large" loading={busy}>本地登录</Button>
    </Form>
    <Typography.Paragraph className="login-hint" type="secondary">本地令牌仅用于建立会话，不保存在浏览器存储中。</Typography.Paragraph>
  </Card></main>;
}

function Workspace({ session, onLogout }: { session: Session; onLogout: () => void }) {
  const { message, modal } = AntApp.useApp();
  const [status, setStatus] = useState<Meta>({}); const statusRef = useRef<Meta>({});
  const [view, setView] = useState<ViewState>({ data: EMPTY_GRAPH, meta: {}, mode: 'overview' });
  const viewRef = useRef(view); viewRef.current = view;
  const [history, setHistory] = useState<ViewState[]>([]);
  const [busy, setBusy] = useState(false); const loadSerial = useRef(0);
  const [problem, setProblem] = useState('');
  const [query, setQuery] = useState(''), [results, setResults] = useState<Entity[]>([]), [searching, setSearching] = useState(false), [searchOpen, setSearchOpen] = useState(false);
  const [searchProblem, setSearchProblem] = useState('');
  const [project, setProject] = useState(() => new URLSearchParams(location.search).get('project') || '');
  const [environment, setEnvironment] = useState(() => new URLSearchParams(location.search).get('environment') || '');
  const [kind, setKind] = useState<string | undefined>();
  const [includeHistory, setIncludeHistory] = useState(false);
  const [screen, setScreen] = useState('graph');
  const [layoutKey, setLayoutKey] = useState(0);
  const [expansionDepth, setExpansionDepth] = useState(1);
  const [editor, setEditor] = useState<EditorState>();
  const [editorBinding, setEditorBinding] = useState<Meta>({});
  const [pending, setPending] = useState<Pending>();
  const [preview, setPreview] = useState<Envelope>();
  const [previewBusy, setPreviewBusy] = useState(false), [saving, setSaving] = useState(false);
  const [receipt, setReceipt] = useState<Envelope>();
  const [unresolved, setUnresolved] = useState(() => persistedReceipt(session.principal.id));
  const [receiptOpen, setReceiptOpen] = useState(false);
  const [conflict, setConflict] = useState<{ result: Envelope; current?: unknown }>();
  const [relation, setRelation] = useState<Relation>();
  const [inspection, setInspection] = useState<{ title: string; result: unknown }>();
  const [audit, setAudit] = useState<unknown[]>();
  const [rows, setRows] = useState<Entity[]>([]), [listCursor, setListCursor] = useState<string>(), [listBusy, setListBusy] = useState(false);
  const editorAllowed = session.principal.role === 'editor';
  const generationChanged = !!editor && !!editorBinding.generation && editorBinding.generation !== status.generation;
  const changed = view.meta.db_revision !== undefined && status.db_revision !== undefined && (view.meta.db_revision !== status.db_revision || view.meta.generation !== status.generation);

  const updateMeta = useCallback((meta: Meta) => {
    if (!meta.generation) return;
    const next = { ...statusRef.current, ...meta }; statusRef.current = next; setStatus(next);
  }, []);
  function report(error: unknown) {
    if (error instanceof APIError && error.status === 401) { onLogout(); return; }
    setProblem(errorText(error));
  }
  async function refreshStatus() {
    try { const r = await request<Meta>('/status'); updateMeta({ ...r.data, ...r.meta }); }
    catch (e) { if (e instanceof APIError && e.status === 401) onLogout(); }
  }
  useEffect(() => {
    void refreshStatus();
    const t = window.setInterval(() => { if (document.visibilityState === 'visible') void refreshStatus(); }, 15000);
    const focus = () => void refreshStatus(); window.addEventListener('focus', focus);
    return () => { clearInterval(t); window.removeEventListener('focus', focus); };
  }, []);

  function remember() { setHistory(h => [...h.slice(-11), viewRef.current]); }
  async function overview(addHistory = false) {
    const serial = ++loadSerial.current; setBusy(true); setProblem('');
    try {
      const filters: Dict = {}; if (project) filters.project = project; if (environment) filters.environment = environment;
      const r = await post('/views/topology', { view: 'overview', filters, limits: { nodes: 50, edges: 100 } });
      if (serial !== loadSerial.current) return;
      if (addHistory) remember(); else setHistory([]);
      updateMeta(r.meta); setView({ data: graph(r.data), meta: r.meta, mode: 'overview' }); setRelation(undefined); setLayoutKey(k => k + 1);
    } catch (e) { if (serial === loadSerial.current) report(e); } finally { if (serial === loadSerial.current) setBusy(false); }
  }
  useEffect(() => {
    const params = new URLSearchParams(location.search); project ? params.set('project', project) : params.delete('project'); environment ? params.set('environment', environment) : params.delete('environment'); historyReplace(params);
    void overview();
  }, [project, environment]);
  useEffect(() => {
    const id = new URLSearchParams(location.search).get('entity'); if (id) void selectEntity(id, true);
  }, []);
  function historyReplace(params: URLSearchParams) { const suffix = params.toString(); window.history.replaceState(null, '', `${location.pathname}${suffix ? `?${suffix}` : ''}`); }

  useEffect(() => {
    const controller = new AbortController();
    if (!query.trim()) { setResults([]); setSearchProblem(''); setSearching(false); return; }
    setSearching(true);
    const timer = setTimeout(async () => {
      try {
        const filters: Dict[] = []; if (project) filters.push({ field: 'project', op: 'eq', value: project }); if (environment) filters.push({ field: 'environment', op: 'eq', value: environment });
        const r = await request('/search/entities', { method: 'POST', body: { query: query.trim(), kind, filters, limit: 20, include_deprecated: includeHistory }, signal: controller.signal });
        if (!controller.signal.aborted) { setResults(items<Entity>(r.data)); setSearchProblem(''); }
      } catch (e) { if (!controller.signal.aborted) { setResults([]); setSearchProblem(errorText(e)); } }
      finally { if (!controller.signal.aborted) setSearching(false); }
    }, 280);
    return () => { clearTimeout(timer); controller.abort(); };
  }, [query, project, environment, kind, includeHistory]);

  async function selectEntity(id: string, center = false, push = true) {
    const serial = ++loadSerial.current; setBusy(true); setProblem(''); setAudit(undefined);
    try {
      const er = await request(`/entities/${encodeURIComponent(id)}`);
      const selected = entity(er.data);
      const gr = selected.status === 'deprecated' ? { ...er, data: { nodes: [selected], edges: [] } } : await post('/graph/neighbors', { mode: 'neighbors', entity_id: id, direction: 'both', depth: 1, limits: { nodes: 50, edges: 100 } });
      if (serial !== loadSerial.current) return;
      if (er.meta.generation !== gr.meta.generation || er.meta.db_revision !== gr.meta.db_revision) throw new Error('读取期间资产发生变化，请重新选择以获得一致视图。');
      const incoming = graph(gr.data), current = viewRef.current;
      if (!incoming.nodes.some(n => n.id === selected.id)) incoming.nodes.unshift(selected);
      const same = current.meta.generation === gr.meta.generation && current.meta.db_revision === gr.meta.db_revision;
      if (push) remember();
      let data = incoming;
      if (!center && same) {
        const nodes = new Map(current.data.nodes.map(n => [n.id, n])); incoming.nodes.forEach(n => nodes.set(n.id, n));
        if (nodes.size > 120) { void message.info('画布达到 120 个实体预算，已以当前实体开始局部探索。'); center = true; }
        else { const edges = new Map(current.data.edges.map(e => [e.id, e])); incoming.edges.forEach(e => edges.set(e.id, e)); data = { nodes: [...nodes.values()], edges: [...edges.values()].slice(0, 240), truncated: incoming.truncated || edges.size > 240 }; }
      }
      updateMeta(gr.meta); setView({ data, selected, meta: gr.meta, mode: center ? 'neighbors' : current.mode }); setExpansionDepth(1); setRelation(undefined); setSearchOpen(false); setScreen('graph');
      if (center || !same) setLayoutKey(k => k + 1);
      const params = new URLSearchParams(location.search); params.set('entity', id); historyReplace(params);
    } catch (e) { if (serial === loadSerial.current) report(e); } finally { if (serial === loadSerial.current) setBusy(false); }
  }
  async function topology(mode: 'traffic' | 'deployment') {
    if (!view.selected) return; if (view.selected.status === 'deprecated') { void message.info('退役资产可查看详情；当前图模板只包含未退役记录。'); return; } setBusy(true); setProblem('');
    try { const r = await post('/views/topology', { view: mode, root_id: view.selected.id, depth: 2, limits: { nodes: 100, edges: 200, paths: 20 } }); remember(); updateMeta(r.meta); setView({ data: graph(r.data), selected: view.selected, meta: r.meta, mode }); setLayoutKey(k => k + 1); }
    catch (e) { report(e); } finally { setBusy(false); }
  }
  function back() {
    const previous = history.at(-1); if (!previous) return;
    if (previous.meta.generation !== status.generation || previous.meta.db_revision !== status.db_revision) { void message.info('历史视图版本已过期，正在重新读取。'); previous.selected ? void selectEntity(previous.selected.id, true, false) : void overview(); }
    else { setView(previous); setLayoutKey(k => k + 1); }
    setHistory(h => h.slice(0, -1));
  }
  function collapse() { if (!view.selected) return; void selectEntity(view.selected.id, true); }
  async function expand() {
    if (!view.selected) return; if (view.selected.status === 'deprecated') { void message.info('退役资产可查看详情；当前邻接图只包含未退役记录。'); return; } setBusy(true); setProblem('');
    try {
      const depth = Math.min(5, expansionDepth + 1);
      const r = await post('/graph/neighbors', { mode: 'neighbors', entity_id: view.selected.id, direction: 'both', depth, limits: { nodes: 120, edges: 240 } });
      remember(); updateMeta(r.meta); const incoming = graph(r.data);
      if (r.meta.generation === view.meta.generation && r.meta.db_revision === view.meta.db_revision) {
        const ns = new Map(view.data.nodes.map(n => [n.id, n])); incoming.nodes.forEach(n => ns.set(n.id, n));
        if (ns.size <= 120) { const es = new Map(view.data.edges.map(e => [e.id, e])); incoming.edges.forEach(e => es.set(e.id, e)); incoming.nodes = [...ns.values()]; incoming.edges = [...es.values()].slice(0, 240); incoming.truncated ||= es.size > 240; }
        else void message.info('画布达到预算，已将当前实体设为探索中心。');
      }
      setExpansionDepth(depth); setView({ data: incoming, selected: view.selected, meta: r.meta, mode: 'neighbors' });
      if (incoming.truncated || r.meta.truncated) void message.info('已达到本次展开上限，请选择相邻实体继续探索。');
    } catch (e) { report(e); } finally { setBusy(false); }
  }
  async function openRelation(id: string, aggregate?: Dict) {
    if (aggregate) {
      if (!aggregate.projection_ref) { setInspection({ title: '聚合投影', result: aggregate }); return; }
      try { const r = await post('/views/topology', { view: 'overview', projection_ref: aggregate.projection_ref, limit: 20 }); setInspection({ title: '投影的真实成员与证据', result: r.data }); }
      catch (e) { report(e); } return;
    }
    try { const r = await request<Relation>(`/relations/${encodeURIComponent(id)}`); setRelation(r.data); updateMeta(r.meta); } catch (e) { report(e); }
  }
  async function inspectSelected() {
    if (!view.selected) return;
    try { const r = view.selected.kind === 'host' ? await post('/views/hosts/inspect', { host_id: view.selected.id }) : await request(`/views/services/${encodeURIComponent(view.selected.id)}`); setInspection({ title: view.selected.kind === 'host' ? '部署服务与管理入口' : '服务部署与依赖', result: r.data }); } catch (e) { report(e); }
  }
  async function getAudit() {
    if (!view.selected) return;
    try { const r = await request(`/changes?entity_id=${encodeURIComponent(view.selected.id)}&limit=20`); setAudit(items(r.data)); } catch (e) { report(e); }
  }
  async function loadList(cursor?: string) {
    setListBusy(true);
    try {
      const q = new URLSearchParams({ limit: '50' }); if (kind) q.set('kind', kind); if (project) q.append('filter', `project=${project}`); if (environment) q.append('filter', `environment=${environment}`); if (includeHistory) q.set('include_deprecated', 'true'); if (cursor) q.set('cursor', cursor);
      const r = await request<Dict>(`/entities?${q}`); setRows(previous => cursor ? [...previous, ...items<Entity>(r.data)] : items<Entity>(r.data)); setListCursor(String(r.data.next_cursor || r.meta.next_cursor || '') || undefined); updateMeta(r.meta);
    } catch (e) { report(e); } finally { setListBusy(false); }
  }
  useEffect(() => { if (screen === 'table') void loadList(); }, [screen, kind, project, environment, includeHistory]);

  function openEditor(state: EditorState) { setEditor(state); setEditorBinding({ ...view.meta, ...statusRef.current }); setConflict(undefined); }
  function headers(p: Pending): Record<string, string> { return { 'X-CMDB-Generation': p.generation, 'Idempotency-Key': p.requestId, ...(p.revision === undefined ? {} : { 'X-CMDB-Revision': String(p.revision) }) }; }
  function prepare(intent: Intent, forPreview: boolean, binding = editorBinding) {
    if (unresolved) { void message.warning('请先核对上次提交结果。'); setReceiptOpen(true); return; }
    const generation = binding.generation || status.generation;
    if (!generation || generation !== status.generation) { void message.error('数据库代际已变化，请关闭草稿并重新读取。'); return; }
    const p: Pending = { intent, requestId: copyID(), generation, revision: binding.db_revision ?? status.db_revision };
    setPending(p); setConflict(undefined);
    if (forPreview) void previewIntent(p); else void commit(p);
  }
  function payload(p: Pending, dryRun = false) {
    return p.intent.workflow ? { ...p.intent.body, expected_generation: p.generation, if_db_revision: p.revision, ...(dryRun ? { dry_run: true } : { request_id: p.requestId }) } : { schema_version: 1, expected_generation: p.generation, if_db_revision: p.revision, operations: p.intent.operations };
  }
  async function previewIntent(p: Pending) {
    setPreviewBusy(true); setPreview(undefined);
    try { const r = await post(p.intent.workflow || '/changes/preview', payload(p, !!p.intent.workflow), { 'X-CMDB-Generation': p.generation }); setPreview(r); }
    catch (e) { await handleWriteError(e); } finally { setPreviewBusy(false); }
  }
  async function handleWriteError(e: unknown) {
    if (e instanceof APIError) {
      if (e.result.error?.code === 'REVISION_CONFLICT' || e.result.error?.code === 'GENERATION_MISMATCH' || e.result.error?.code === 'PRECONDITION_REQUIRED' || e.result.error?.code === 'ALREADY_EXISTS') {
        let current: unknown;
        if (editor?.record) { try { const r = await request(`/${editor.type === 'relation' ? 'relations' : 'entities'}/${encodeURIComponent(editor.record.id)}`); current = r.data; updateMeta(r.meta); } catch { /* Error remains visible. */ } }
        setConflict({ result: e.result, current }); return;
      }
      setReceipt(e.result); setReceiptOpen(true);
    } else report(e);
  }
  async function commit(p: Pending) {
    if (saving) return;
    setSaving(true);
    setUnresolved({ requestId: p.requestId, generation: p.generation });
    try { sessionStorage.setItem(`cmdb-pending-request:${session.principal.id}`, JSON.stringify({ requestId: p.requestId, generation: p.generation })); } catch { /* Keep the live request ID available when browser storage is disabled. */ }
    try {
      const r = await post(p.intent.workflow || '/changes/apply', payload(p), headers(p));
      setReceipt(r); setReceiptOpen(true); setPreview(undefined); setEditor(undefined); setPending(undefined); clearPending(); updateMeta(r.meta);
      void message.success(r.meta.committed === false ? '请求已完成，记录无需更改' : '变更已提交'); await reloadAfterWrite();
    } catch (e) {
      const result = e instanceof APIError ? e.result : undefined;
      if (result?.meta.committed === false) clearPending();
      if (result?.meta.committed === true) { clearPending(); setEditor(undefined); setPreview(undefined); updateMeta(result.meta); await reloadAfterWrite(); }
      await handleWriteError(e);
    } finally { setSaving(false); }
  }
  function clearPending() { setUnresolved(undefined); try { sessionStorage.removeItem(`cmdb-pending-request:${session.principal.id}`); } catch { /* Optional browser persistence. */ } }
  async function checkReceipt() {
    if (!unresolved) return; setSaving(true);
    try {
      const r = await request(`/receipts/${encodeURIComponent(unresolved.requestId)}?generation=${encodeURIComponent(unresolved.generation)}`);
      const data = r.data as Dict, original = data?.response as Envelope | undefined;
      setReceipt(original ? { ...original, meta: { ...original.meta, ...r.meta, committed: data.committed as boolean, committed_revision: data.committed_revision } } : r); setReceiptOpen(true);
      if (r.meta.committed === true || data?.request_id) { clearPending(); setEditor(undefined); setPreview(undefined); updateMeta(r.meta); await reloadAfterWrite(); }
    }
    catch (e) { if (e instanceof APIError && e.result.error?.code === 'NOT_FOUND') { void message.warning('暂未找到回执，这不能证明请求已取消。请稍后再次核对。'); setReceipt({ ...e.result, meta: { ...e.result.meta, committed: null }, error: { code: 'OUTCOME_UNKNOWN', message: '暂未找到回执，提交结果仍待核对。' } }); } else await handleWriteError(e); }
    finally { setSaving(false); }
  }
  async function reloadAfterWrite() { if (screen === 'table') await loadList(); if (view.selected) await selectEntity(view.selected.id, true, false); else await overview(); }
  function retire(record: Entity | Relation, type: 'entity' | 'relation') {
    const intent = { title: `退役${type === 'entity' ? '资产及其活动关系' : '关系'}`, operations: [{ op: `${type}.retire`, id: record.id, if_revision: record.revision }] };
    setEditorBinding({ ...view.meta }); prepare(intent, true, view.meta);
  }
  async function logout() { try { await post('/auth/logout', {}); setCSRF(''); onLogout(); } catch (e) { report(e); } }

  const selected = view.selected;
  const adjacent = selected ? view.data.edges.filter(e => e.from_id === selected.id || e.to_id === selected.id) : [];
  const filtersContent = <div className="filter-form"><Typography.Title level={5}>缩小资产范围</Typography.Title><Form layout="vertical"><Form.Item label="项目"><Input value={project} onChange={e => setProject(e.target.value)} allowClear placeholder="全部项目" /></Form.Item><Form.Item label="环境"><Input value={environment} onChange={e => setEnvironment(e.target.value)} allowClear placeholder="全部环境" /></Form.Item><Form.Item label="资产类型（搜索与列表）"><Select allowClear value={kind} onChange={setKind} options={KINDS.map(k => ({ value: k, label: KIND_NAMES[k] }))} placeholder="全部类型" /></Form.Item><Space><Switch checked={includeHistory} onChange={setIncludeHistory} size="small" /><Typography.Text>搜索与列表包含退役记录</Typography.Text></Space></Form></div>;
  const sourceContent = <List size="small" locale={{ emptyText: '暂无来源证据，不能据此判断实时状态。' }} dataSource={recordEvidence(selected)} renderItem={e => <List.Item><div><strong>{String(e.title || e.heading || e.source || e.path || '来源引用')}</strong><div className="muted-text break-all">{String(e.path || e.source || '')}{e.line_start ? `:${e.line_start}${e.line_end ? `–${e.line_end}` : ''}` : ''}</div>{e.recorded_at && <div className="muted-text">记录于 {String(e.recorded_at)}</div>}<Typography.Text code>{String(e.field || e.field_path || '')}</Typography.Text></div></List.Item>} />;

  return <div className="workspace"><header className="topbar"><a className="brand" href="/" aria-label="CMDB 首页"><span className="brand-symbol"><ApartmentOutlined /></span><span>CMDB<span className="brand-sub">资产工作台</span></span></a><div className="global-search"><AutoComplete value={query} onChange={setQuery} open={searchOpen && !!query.trim()} onFocus={() => setSearchOpen(true)} onBlur={() => setTimeout(() => setSearchOpen(false), 180)} onSelect={id => { void selectEntity(id, true); }} options={results.map(e => ({ value: e.id, label: <div className="search-option"><span><Tag>{KIND_NAMES[e.kind] || e.kind}</Tag><strong>{e.name || e.id}</strong></span><small>{[e.project, e.scope, e.addresses?.join(', '), e.id].filter(Boolean).join(' · ')}</small></div> }))} notFoundContent={<div className="search-empty">{searching ? <Spin size="small" /> : searchProblem || '未找到匹配实体。试试名称、IP、域名或 ID。'}</div>} popupMatchSelectWidth={640}><Input prefix={<SearchOutlined />} allowClear aria-label="全局搜索资产" placeholder="搜索名称、IP、域名或 ID…" size="large" suffix={<span className="search-scope">整库</span>} /></AutoComplete></div><Space><MCPAccess admin={!!session.principal.admin} /><Tag>{editorAllowed ? '编辑者' : '只读'}</Tag><Tooltip title="退出会话"><Button type="text" icon={<LogoutOutlined />} aria-label="退出登录" onClick={() => void logout()} /></Tooltip></Space></header>
    <div className="workspace-heading"><div><div className="eyebrow">ASSET RELATIONSHIPS</div><Typography.Title level={3}>资产关系</Typography.Title><Typography.Text type="secondary">从总览找到目标，再沿着连接探索。</Typography.Text></div><Space wrap><Popover trigger="click" placement="bottomRight" content={filtersContent}><Button icon={<FilterOutlined />} type={project || environment || kind || includeHistory ? 'primary' : 'default'}>筛选{[project, environment, kind].filter(Boolean).length ? ` · ${[project, environment, kind].filter(Boolean).length}` : ''}</Button></Popover><Segmented value={screen} onChange={v => setScreen(String(v))} options={[{ label: '关系图', value: 'graph', icon: <ApartmentOutlined /> }, { label: '资产列表', value: 'table', icon: <TableOutlined /> }]} />{editorAllowed && <Button type="primary" icon={<PlusOutlined />} onClick={() => openEditor({ type: 'entity' })}>新增资产</Button>}</Space></div>
    {problem && <Alert showIcon type="error" message={problem} closable onClose={() => setProblem('')} className="page-alert" />}
    {changed && <Alert showIcon type={view.meta.generation !== status.generation ? 'warning' : 'info'} message={view.meta.generation !== status.generation ? '数据库代际已变化，请重新读取。旧草稿不能直接提交。' : '资产已由其它入口更新。现有画布保留，刷新可读取最新版本。'} action={<Button size="small" onClick={() => void reloadAfterWrite()}>刷新视图</Button>} className="page-alert" />}
    {unresolved && <Alert showIcon type="warning" message="有一笔提交结果待核对" description={<Typography.Text code>{unresolved.requestId}</Typography.Text>} action={<Button size="small" loading={saving} onClick={() => void checkReceipt()}>查询回执</Button>} className="page-alert" />}
    {status.index_state && status.index_state !== 'ready' && <Alert showIcon type="warning" message="全文索引尚未就绪，精确查询与资产浏览仍可使用。" className="page-alert" />}
    <main className={`main-panel ${selected && screen === 'graph' ? 'with-details' : ''}`}>
      <section className="graph-panel"><div className="graph-toolbar"><Space size={6} wrap><Button icon={<ArrowLeftOutlined />} disabled={!history.length || busy} onClick={back} aria-label="返回上一个视图" /><Button onClick={() => { const p = new URLSearchParams(location.search); p.delete('entity'); historyReplace(p); void overview(true); }} icon={<ApartmentOutlined />}>总览</Button><Divider type="vertical" /><Typography.Text strong>{view.mode === 'overview' ? '按项目 / 主机总览' : view.mode === 'traffic' ? '访问链路' : view.mode === 'deployment' ? '部署拓扑' : '局部探索'}</Typography.Text><Tag bordered={false}>{screen === 'graph' ? `${view.data.nodes.length} 个实体` : `${rows.length} 条已加载`}</Tag></Space><Space><Tooltip title="重新布局（会调整当前节点位置）"><Button type="text" icon={<ExpandOutlined />} aria-label="重新布局" onClick={() => setLayoutKey(k => k + 1)} /></Tooltip><Tooltip title="刷新"><Button type="text" icon={<ReloadOutlined spin={busy} />} aria-label="刷新资产视图" onClick={() => void reloadAfterWrite()} /></Tooltip></Space></div>
        {screen === 'graph' ? <div className="canvas-wrapper"><Spin spinning={busy} className="graph-spinner" /><Suspense fallback={<div className="startup-graph"><Spin /></div>}><AssetGraph data={view.data} selected={selected?.id} onSelect={id => void selectEntity(id)} onRelation={(id, a) => void openRelation(id, a)} layoutKey={layoutKey} traffic={view.mode === 'traffic'} storageKey={`cmdb-layout:${status.instance_id || 'local'}:${view.meta.generation || ''}:${project}:${environment}`} /></Suspense>{!busy && !view.data.nodes.length && <div className="canvas-empty"><Empty image={Empty.PRESENTED_IMAGE_SIMPLE} description={<><Typography.Title level={4}>当前范围暂无总览节点</Typography.Title><Typography.Paragraph type="secondary">可搜索已有实体、录入主机，或迁移台账候选。<br />如果设置了筛选，也可以先清空筛选条件。</Typography.Paragraph></>}>{editorAllowed && <Button type="primary" icon={<PlusOutlined />} onClick={() => openEditor({ type: 'entity' })}>登记主机</Button>}</Empty></div>}<div className="graph-legend"><span><i className="host-dot" />主机</span><span><i className="service-dot" />服务</span><span><i className="route-dot" />域名 / 路由</span><span>→ 记录中的关系方向</span></div></div> : <div className="asset-table"><Table<Entity> rowKey="id" dataSource={rows} loading={listBusy} pagination={false} scroll={{ x: 760 }} locale={{ emptyText: '暂无资产记录' }} columns={[{ title: '名称 / ID', key: 'name', render: (_, e) => <Button type="link" className="table-name" onClick={() => void selectEntity(e.id, true)}>{e.name || e.id}<small>{e.id}</small></Button> }, { title: '类型', dataIndex: 'kind', render: k => <Tag>{KIND_NAMES[k] || k}</Tag> }, { title: '项目', dataIndex: 'project', render: v => v || '—' }, { title: '地址', dataIndex: 'addresses', render: v => v?.join(', ') || '—' }, { title: '状态', key: 'status', render: (_, e) => <StatusTags record={e} /> }]} />{listCursor && <Button block onClick={() => void loadList(listCursor)} loading={listBusy}>加载更多</Button>}</div>}
        <div className="canvas-footer"><span>{view.data.truncated || view.meta.truncated ? '已达到本次查询上限；请筛选或以实体为中心继续探索。' : '基于已登记记录，不代表实时连通或物理布线。'}</span><span>版本 {String(view.meta.db_revision ?? '—')}</span></div>
      </section>
      {selected && screen === 'graph' && <aside className="details-panel"><div className="details-heading"><Tag>{KIND_NAMES[selected.kind] || selected.kind}</Tag><Button type="text" size="small" icon={<CloseOutlined />} aria-label="关闭实体详情" onClick={() => { setView(v => ({ ...v, selected: undefined })); }} /></div><Typography.Title level={4} className="entity-name">{selected.name || selected.id}</Typography.Title><Typography.Text code copyable className="entity-id">{selected.id}</Typography.Text><div className="entity-status"><StatusTags record={selected} /></div><Space className="entity-actions" wrap><Button size="small" icon={<AimOutlined />} onClick={() => void selectEntity(selected.id, true)}>以此为中心</Button><Button size="small" icon={<BranchesOutlined />} onClick={() => void expand()}>继续展开</Button><Button size="small" onClick={collapse}>收起分支</Button>{editorAllowed && <Button size="small" icon={<EditOutlined />} onClick={() => openEditor({ type: 'entity', record: selected })}>编辑</Button>}</Space>
        <Tabs size="small" defaultActiveKey="relations" items={[{ key: 'relations', label: `关联 · ${adjacent.length}`, children: <><Space wrap className="mb16"><Button size="small" onClick={() => void topology('deployment')} disabled={!['host', 'service', 'endpoint', 'resource'].includes(selected.kind)}>部署拓扑</Button><Button size="small" onClick={() => void topology('traffic')} disabled={!['domain', 'route', 'endpoint', 'service', 'host', 'resource'].includes(selected.kind)}>访问链路</Button>{['host', 'service'].includes(selected.kind) && <Button size="small" onClick={() => void inspectSelected()}>{selected.kind === 'host' ? '部署与管理入口' : '服务摘要'}</Button>}</Space><List size="small" dataSource={adjacent} locale={{ emptyText: '暂无直接关系记录' }} renderItem={e => { const out = e.from_id === selected.id, id = out ? e.to_id : e.from_id, neighbor = view.data.nodes.find(n => n.id === id); return <List.Item className="neighbor-item"><div><button className="neighbor-link" onClick={() => void selectEntity(id)}>{neighbor?.name || id}</button><div><button className="relation-link" onClick={() => void openRelation(e.id)}>{out ? '→' : '←'} {RELATION_NAMES[e.kind] || e.kind}</button><small>{KIND_NAMES[neighbor?.kind || ''] || neighbor?.kind || '实体'}</small></div></div></List.Item>; }} />{editorAllowed && <Button block type="dashed" icon={<PlusOutlined />} className="mt16" onClick={() => openEditor({ type: 'relation', from: selected })}>建立关系</Button>}</> }, { key: 'attributes', label: '属性', children: <><Descriptions column={1} size="small" items={['project', 'environment', 'scope', 'owner', 'addresses', 'port', 'protocol', 'uri', 'runtime_state', 'last_verified_at', 'revision'].map(key => ({ key, label: ({ project: '项目', environment: '环境', scope: '范围', owner: '负责人', addresses: '地址', port: '端口', protocol: '协议', uri: 'URI', runtime_state: '运行观察', last_verified_at: '核验时间', revision: '版本' } as Dict)[key] as string, children: Array.isArray(selected[key]) ? (selected[key] as string[]).join(', ') : String(selected[key] ?? '—') }))} /><Divider /><JSONView value={selected.attributes || {}} />{editorAllowed && <Button danger size="small" icon={<DeleteOutlined />} onClick={() => retire(selected, 'entity')}>退役资产</Button>}</> }, { key: 'sources', label: '来源', children: sourceContent }, { key: 'audit', label: '变更', children: <><Button size="small" icon={<HistoryOutlined />} onClick={() => void getAudit()}>读取最近变更</Button>{audit && <List dataSource={audit} renderItem={a => <List.Item><JSONView value={a} /></List.Item>} locale={{ emptyText: '暂无变更记录' }} />}</> }]} />
      </aside>}
    </main>
    <footer className="workspace-footer"><Space size={10}><Badge color="#6c8b98" text="本机资产记录" /><span>{status.index_state ? `检索 ${status.index_state}` : ''}</span>{project && <Tag>{project}</Tag>}</Space><Space><Button type="text" size="small" icon={<HistoryOutlined />} onClick={() => setReceiptOpen(true)}>提交回执</Button>{editorAllowed && <Button type="text" size="small" icon={<CodeOutlined />} onClick={() => openEditor({ type: 'batch' })}>批量变更</Button>}</Space></footer>
    <Editor state={editor} onClose={() => setEditor(undefined)} onIntent={prepare} generationChanged={generationChanged} />
    <Modal open={!!pending && (previewBusy || !!preview)} title={pending?.intent.title || '变更预览'} onCancel={() => { if (!saving) { setPending(undefined); setPreview(undefined); } }} width={820} footer={<Space><Button disabled={saving} onClick={() => { setPending(undefined); setPreview(undefined); }}>返回编辑</Button><Button type="primary" loading={saving} disabled={!preview || !!unresolved || pending?.generation !== status.generation} onClick={() => pending && void commit(pending)}>提交这笔变更</Button></Space>}><Spin spinning={previewBusy}><Alert showIcon type="info" message="预览未写入数据；提交时将再次检查版本。" className="mb16" />{preview?.warnings?.map(w => <Alert key={w} type="warning" message={w} className="mb16" />)}<JSONView value={preview?.data ?? pending?.intent.operations} /></Spin></Modal>
    <Modal open={!!conflict} title="变更未提交，保留了你的草稿" onCancel={() => setConflict(undefined)} footer={<Button onClick={() => setConflict(undefined)}>返回草稿调整</Button>} width={820}><Alert type="warning" showIcon message={conflict?.result.error?.message || '版本冲突'} description="请核对当前值，关闭旧草稿后重新读取并编辑。系统不会自动覆盖。" className="mb16" /><Tabs items={[{ key: 'details', label: '冲突详情', children: <JSONView value={conflict?.result.error?.details} /> }, { key: 'current', label: '服务端当前值', children: <JSONView value={conflict?.current || '请刷新实体后重新读取'} /> }, { key: 'intent', label: '本次意图', children: <JSONView value={pending?.intent} /> }]} /></Modal>
    <Drawer open={receiptOpen} onClose={() => setReceiptOpen(false)} width={680} title="提交回执与结果核对">{unresolved && pending && pending.requestId === unresolved.requestId && pending.generation === status.generation && <Button className="mb16" loading={saving} onClick={() => void commit(pending)}>以原请求编号重放相同请求</Button>}{unresolved && status.generation && unresolved.generation !== status.generation && <Alert className="mb16" type="warning" message="该请求属于旧数据库代际" description="可以查询旧回执；旧请求无法写入当前代际。重新读取后再构造新变更。" action={<Button onClick={() => { clearPending(); setPending(undefined); setEditor(undefined); void reloadAfterWrite(); }}>清理旧代际草稿</Button>} />}{unresolved && <Alert showIcon type="warning" message="结果待核对" description={unresolved.requestId} action={<Button onClick={() => void checkReceipt()} loading={saving}>查询回执</Button>} className="mb16" />}{receipt ? <><Alert type={receipt.meta.committed === true ? (receipt.ok ? 'success' : 'warning') : receipt.meta.committed === null ? 'warning' : receipt.ok ? 'info' : 'error'} showIcon message={receipt.meta.committed === true ? receipt.ok ? '已提交' : '已提交，后续处理需要修复' : receipt.meta.committed === null ? '提交结果未知' : receipt.ok ? '请求已完成' : '未提交'} description={receipt.error?.message} className="mb16" /><JSONView value={receipt} /></> : !unresolved && <Empty description="暂无本次会话的提交回执" />}</Drawer>
    <Drawer open={!!relation} onClose={() => setRelation(undefined)} width={560} title="关系详情">{relation && <><Tag>{RELATION_NAMES[relation.kind] || relation.kind}</Tag><Typography.Paragraph className="break-all">{relation.from_id}<br />↓ {relation.kind}<br />{relation.to_id}</Typography.Paragraph><StatusTags record={relation} /><Divider /><JSONView value={relation} />{editorAllowed && <Space><Button icon={<EditOutlined />} onClick={() => { openEditor({ type: 'relation', record: relation }); setRelation(undefined); }}>编辑关系</Button><Button danger icon={<DeleteOutlined />} onClick={() => retire(relation, 'relation')}>退役关系</Button></Space>}</>}</Drawer>
    <Drawer open={!!inspection} onClose={() => setInspection(undefined)} title={inspection?.title} width={720}><JSONView value={inspection?.result} /></Drawer>
  </div>;
}

export default function App() {
  const [session, setSession] = useState<Session>(), [starting, setStarting] = useState(true);
  useEffect(() => { request<Session>('/auth/session').then(r => { setCSRF(r.data.csrf_token); setSession(r.data); }).catch(() => {}).finally(() => setStarting(false)); }, []);
  return <ConfigProvider><AntApp>{starting ? <div className="startup"><Spin size="large" tip="正在连接资产工作台…" /></div> : session ? <Workspace session={session} onLogout={() => { setSession(undefined); setCSRF(''); }} /> : <Login onLogin={setSession} />}</AntApp></ConfigProvider>;
}
