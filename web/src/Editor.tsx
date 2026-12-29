import { useEffect, useState } from 'react';
import { Alert, Button, Checkbox, Collapse, Divider, Drawer, Form, Input, InputNumber, Select, Space, Typography } from 'antd';
import { MinusCircleOutlined, PlusOutlined } from '@ant-design/icons';
import { Dict, Entity, items, KIND_NAMES, KINDS, post, pretty, recordEvidence, Relation, RELATION_NAMES, RELATIONS, STATUS_NAMES } from './api';

export interface Intent { title: string; operations?: Dict[]; workflow?: string; body?: Dict }
export interface EditorState { type: 'entity' | 'relation' | 'batch'; record?: Entity | Relation; from?: Entity }
interface Props { state?: EditorState; onClose: () => void; onIntent: (intent: Intent, preview: boolean) => void; generationChanged: boolean }

function cleanArray(value: unknown): string[] { return Array.isArray(value) ? value.map(String).filter(Boolean) : []; }
function parseJSON(text: unknown, expected: 'array' | 'object', fallback: unknown) {
  if (!text) return fallback;
  const value = JSON.parse(String(text));
  if (expected === 'array' ? !Array.isArray(value) : (value === null || Array.isArray(value) || typeof value !== 'object')) throw new Error(expected === 'array' ? '证据必须是 JSON 数组' : '附加属性必须是 JSON 对象');
  return value;
}

function EntitySelect({ value, onChange, disabled }: { value?: string; onChange?: (value: string) => void; disabled?: boolean }) {
  const [options, setOptions] = useState<{ label: string; value: string }[]>([]);
  const [loading, setLoading] = useState(false);
  async function search(query: string) {
    if (!query.trim()) return;
    setLoading(true);
    try { const r = await post('/search/entities', { query, limit: 20 }); setOptions(items<Entity>(r.data).map(e => ({ value: e.id, label: `${e.name || e.id} · ${KIND_NAMES[e.kind] || e.kind} · ${e.id}` }))); }
    finally { setLoading(false); }
  }
  return <Select showSearch aria-label="选择关联实体" value={value} disabled={disabled} onChange={onChange} filterOption={false} onSearch={q => { void search(q).catch(() => setOptions([])); }} loading={loading} options={value && !options.some(o => o.value === value) ? [{ value, label: value }, ...options] : options} placeholder="搜索名称、IP 或实体 ID" notFoundContent={loading ? '正在搜索…' : '输入名称、IP 或 ID 搜索'} />;
}

export default function Editor({ state, onClose, onIntent, generationChanged }: Props) {
  const [form] = Form.useForm();
  const [failure, setFailure] = useState('');
  const [replacement, setReplacement] = useState(false);
  const kind = Form.useWatch('kind', form);
  const lifecycle = Form.useWatch('status', form);
  const editing = !!state?.record;
  useEffect(() => {
    setFailure(''); setReplacement(false); form.resetFields();
    if (!state) return;
    const r = state.record;
    if (state.type === 'batch') { form.setFieldsValue({ operations: '[\n  \n]' }); return; }
    form.setFieldsValue(r ? { ...r, attributes_text: pretty(r.attributes || {}), evidence_text: pretty(recordEvidence(r)) } : { kind: state.type === 'entity' ? 'host' : 'runs_on', from_id: state.from?.id, status: 'active', verification: 'unverified', runtime_state: 'unknown', attributes_text: '{}', evidence_text: '[]', management_access: [] });
  }, [state, form]);
  useEffect(() => {
    if (state?.record?.status === 'deprecated' && lifecycle === 'active') form.setFieldsValue({ verification: 'unverified', evidence_text: '[]', last_verified_at: null, runtime_state: 'unknown' });
  }, [lifecycle, state, form]);

  async function submit(preview: boolean) {
    setFailure('');
    try {
      const v = await form.validateFields();
      if (!state) return;
      if (state.type === 'batch') {
        const operations = parseJSON(v.operations, 'array', []) as Dict[];
        if (!operations.length || operations.length > 50) throw new Error('每批需要 1–50 项操作。');
        onIntent({ title: `批量变更 · ${operations.length} 项`, operations }, preview); return;
      }
      const common: Dict = { status: v.status, verification: v.verification, last_verified_at: v.last_verified_at || null, attributes: parseJSON(v.attributes_text, 'object', {}), evidence: parseJSON(v.evidence_text, 'array', []) };
      if (state.type === 'entity') {
        const fields: Dict = { ...common, kind: v.kind, name: v.name, aliases: cleanArray(v.aliases), tags: cleanArray(v.tags), addresses: cleanArray(v.addresses) };
        for (const f of ['project', 'environment', 'scope', 'owner', 'protocol', 'uri', 'last_verified_at']) fields[f] = v[f] || null;
        fields.port = v.port === undefined || v.port === null ? null : v.port;
        fields.runtime_state = v.runtime_state || 'unknown';
        if (editing) {
          onIntent({ title: `修改 ${v.name}`, operations: [{ op: 'entity.patch', id: state.record!.id, if_revision: state.record!.revision, patch: fields }] }, preview);
        } else if (v.kind === 'host' && v.management_access?.length) {
          onIntent({ title: `登记主机 ${v.name} 及管理入口`, workflow: '/workflows/host-register', body: { host: { id: v.id, ...fields }, management_access: v.management_access.map((m: Dict) => ({ ...m, transport: 'tcp' })) } }, preview);
        } else onIntent({ title: `新增 ${v.name}`, operations: [{ op: 'entity.create', entity: { id: v.id, ...fields } }] }, preview);
      } else {
        if (editing && replacement) {
          const target: Dict = { from_id: v.from_id, to_id: v.to_id, kind: v.kind, qualifier: v.qualifier || '', patch: common };
          if (v.target_if_revision) target.target_if_revision = v.target_if_revision;
          onIntent({ title: '替换关系身份', operations: [{ op: 'relation.replace', id: state.record!.id, if_revision: state.record!.revision, replacement: target }] }, preview);
        } else if (editing) {
          onIntent({ title: '修改关系', operations: [{ op: 'relation.patch', id: state.record!.id, if_revision: state.record!.revision, patch: common }] }, preview);
        } else onIntent({ title: '新增关系', operations: [{ op: 'relation.create', relation: { ...common, from_id: v.from_id, to_id: v.to_id, kind: v.kind, qualifier: v.qualifier || '' } }] }, preview);
      }
    } catch (e) { if (e instanceof Error) setFailure(e.message); }
  }
  return <Drawer width={620} open={!!state} onClose={onClose} title={state?.type === 'batch' ? '批量变更' : `${editing ? '编辑' : '新增'}${state?.type === 'relation' ? '关系' : '资产'}`} destroyOnClose footer={<div className="drawer-footer"><Button onClick={onClose}>取消</Button><Space><Button disabled={generationChanged} onClick={() => void submit(true)}>预览差异</Button><Button type="primary" disabled={generationChanged} onClick={() => void submit(false)}>保存</Button></Space></div>}>
    {failure && <Alert showIcon type="error" message={failure} className="mb16" />}
    {generationChanged && <Alert showIcon type="error" message="数据库代际已变化" description="此草稿的版本已失效。关闭后重新读取实体，再构造变更。" className="mb16" />}
    {editing && <Alert type="info" className="mb16" message={`基于版本 ${state?.record?.revision} 编辑；并发修改时将保留草稿并显示冲突。`} />}
    <Form form={form} layout="vertical" autoComplete="off" preserve={false}>
      {state?.type === 'batch' ? <><Typography.Paragraph type="secondary">输入结构化 operations。所有操作在一次事务中执行；修改已有对象必须带 if_revision。</Typography.Paragraph><Form.Item name="operations" rules={[{ required: true, message: '请输入操作数组' }]}><Input.TextArea aria-label="批量操作 JSON" className="code-input" rows={20} spellCheck={false} /></Form.Item></> : <>
        {state?.type === 'entity' ? <>
          <div className="form-grid"><Form.Item name="kind" label="资产类型" rules={[{ required: true }]}><Select options={KINDS.map(k => ({ value: k, label: KIND_NAMES[k] }))} /></Form.Item><Form.Item name="name" label="名称" rules={[{ required: true, whitespace: true, message: '请输入名称' }]}><Input aria-label="资产名称" /></Form.Item></div>
          <Form.Item name="id" label="稳定 ID" extra={editing ? '创建后不可修改' : '例如 host:example；更改名称或地址不会改变 ID'} rules={[{ required: !editing, pattern: /^[a-zA-Z0-9][a-zA-Z0-9:._@-]*$/, message: '请输入稳定 ID，使用字母、数字及 :._@- 符号' }]}><Input aria-label="资产 ID" disabled={editing} placeholder="host:example" /></Form.Item>
          <div className="form-grid"><Form.Item name="project" label="项目"><Input /></Form.Item><Form.Item name="environment" label="环境"><Input placeholder="production / development" /></Form.Item></div>
          <Form.Item name="addresses" label="地址"><Select mode="tags" tokenSeparators={[',', ' ']} open={false} placeholder="输入 IP 后按回车" /></Form.Item>
          <div className="form-grid"><Form.Item name="scope" label="网络范围"><Input placeholder="network:example / public" /></Form.Item><Form.Item name="owner" label="负责人"><Input /></Form.Item></div>
          {(kind === 'endpoint' || kind === 'domain' || kind === 'service' || kind === 'route') && <><div className="form-grid"><Form.Item name="protocol" label="协议"><Input placeholder="https / ssh / postgres" /></Form.Item><Form.Item name="port" label="端口"><InputNumber min={1} max={65535} style={{ width: '100%' }} /></Form.Item></div><Form.Item name="uri" label="入口 URI"><Input placeholder="https://example.invalid" /></Form.Item></>}
          <div className="form-grid"><Form.Item name="aliases" label="别名"><Select mode="tags" open={false} /></Form.Item><Form.Item name="tags" label="标签"><Select mode="tags" open={false} /></Form.Item></div>
          <Form.Item name="runtime_state" label="运行观察"><Select options={['unknown', 'running', 'stopped', 'degraded'].map(value => ({ value, label: value }))} /></Form.Item>
          {!editing && kind === 'host' && <><Divider orientation="left">远程管理入口（可选）</Divider><Typography.Paragraph type="secondary">登记直接监听的 SSH / RDP / WinRM 入口，不执行连接测试。</Typography.Paragraph><Form.List name="management_access">{(fields, { add, remove }) => <>{fields.map(field => <div className="access-entry" key={field.key}><div className="form-grid"><Form.Item name={[field.name, 'key']} label="稳定 key" rules={[{ required: true }]}><Input placeholder="ssh-admin" /></Form.Item><Form.Item name={[field.name, 'protocol']} label="协议" rules={[{ required: true }]}><Select options={['ssh', 'rdp', 'winrm'].map(value => ({ value, label: value.toUpperCase() }))} /></Form.Item></div><div className="form-grid"><Form.Item name={[field.name, 'address']} label="监听地址" rules={[{ required: true }]}><Input placeholder="192.0.2.10" /></Form.Item><Form.Item name={[field.name, 'port']} label="端口" rules={[{ required: true }]}><InputNumber min={1} max={65535} /></Form.Item></div><Form.Item name={[field.name, 'scope']} label="网络范围" rules={[{ required: true }]}><Input placeholder="network:example" /></Form.Item><Button type="text" danger icon={<MinusCircleOutlined />} onClick={() => remove(field.name)}>移除此入口</Button></div>)}<Button disabled={fields.length >= 4} icon={<PlusOutlined />} onClick={() => add({})}>添加管理入口</Button></>}</Form.List></>}
        </> : <>
          {editing && <Form.Item><Checkbox checked={replacement} onChange={e => { setReplacement(e.target.checked); if (e.target.checked) { const attrs = state?.record?.attributes || {}; const kept: Dict = {}; for (const k of ['description', 'notes', 'labels']) if (attrs[k] !== undefined) kept[k] = attrs[k]; form.setFieldsValue({ verification: 'unverified', evidence_text: '[]', last_verified_at: null, attributes_text: pretty(kept) }); } }}>更改端点或关系类型（原子替换）</Checkbox></Form.Item>}
          <Form.Item name="from_id" label="起点实体" rules={[{ required: true }]}><EntitySelect disabled={editing && !replacement} /></Form.Item>
          <Form.Item name="kind" label="关系类型" rules={[{ required: true }]}><Select disabled={editing && !replacement} options={RELATIONS.map(k => ({ value: k, label: `${RELATION_NAMES[k]} · ${k}` }))} /></Form.Item>
          <Form.Item name="to_id" label="终点实体" rules={[{ required: true }]}><EntitySelect disabled={editing && !replacement} /></Form.Item>
          <Form.Item name="qualifier" label="限定标识"><Input disabled={editing && !replacement} placeholder="可选，区分同一对实体间的多条关系" /></Form.Item>
          {replacement && <><Alert type="warning" message="替换会退役旧关系；新位置的验证证据需要重新提供。" className="mb16" /><Form.Item name="target_if_revision" label="退役目标版本（仅恢复已有目标时）"><InputNumber min={1} /></Form.Item></>}
        </>}
        <Divider />
        <div className="form-grid"><Form.Item name="status" label="生命周期"><Select options={(state?.type === 'entity' ? ['active', 'stopped', 'unknown', 'deprecated'] : ['active', 'deprecated']).map(value => ({ value, label: STATUS_NAMES[value] }))} /></Form.Item><Form.Item name="verification" label="核验状态"><Select options={['unverified', 'documented', 'verified', 'conflicted'].map(value => ({ value, label: STATUS_NAMES[value] }))} /></Form.Item></div>
        <Form.Item name="last_verified_at" label="核验时间（可选）"><Input placeholder="ISO 8601，须与证据核验范围一致" /></Form.Item>
        <Collapse ghost items={[{ key: 'extra', label: '附加属性与来源证据', children: <><Typography.Paragraph type="secondary">属性须符合服务端 schema。只填写非秘密元数据；证据保留来源引用，不粘贴凭据或原始配置。</Typography.Paragraph><Form.Item name="attributes_text" label="属性 JSON 对象"><Input.TextArea rows={7} spellCheck={false} className="code-input" /></Form.Item><Form.Item name="evidence_text" label="证据 JSON 数组"><Input.TextArea rows={7} spellCheck={false} className="code-input" /></Form.Item></> }]} />
      </>}
    </Form>
  </Drawer>;
}
