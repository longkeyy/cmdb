import { useEffect, useRef, useState } from 'react';
import { Alert, Button, Divider, Drawer, Form, Input, List, Modal, Popconfirm, Segmented, Select, Space, Tabs, Tag, Typography } from 'antd';
import { ApiOutlined, PlusOutlined } from '@ant-design/icons';
import { errorText, post, request } from './api';

const endpoint = '/auth/tokens';
const status = { active: '可用', expired: '已过期', disabled: '已禁用', revoked: '已撤销' };
type Role = 'reader' | 'editor';
interface Token {
  id: string; name: string; role: Role; status: keyof typeof status;
  created_at: string; expires_at?: string; last_used_at?: string; created_by: string;
}
interface Registry {
  tokens: Token[];
  audit: { at: string; actor: string; action: string; id: string }[];
}
const date = (s: string) => new Date(s).toLocaleString();
const roleName = (role: Role) => role === 'reader' ? '只读' : '读写';

function CopyBlock({ value }: { value: string }) {
  return <Typography.Paragraph copyable={{ text: value }} style={{
    background: '#f2f7f7', padding: 16, borderRadius: 10, whiteSpace: 'pre-wrap',
    overflowWrap: 'anywhere', fontFamily: 'monospace', marginTop: 8
  }}>{value}</Typography.Paragraph>;
}

function Guide() {
  const [client, setClient] = useState('Codex');
  const [mode, setMode] = useState('本机桌面');
  const remote = mode === 'SSH 远程';
  const oauth = mode !== '自动化';
  const cli = client === 'Codex' || client === 'Claude Code';
  const vscode = client === 'VS Code';
  const url = location.origin + '/mcp';
  const variable = client === 'Claude Code' ? '${CMDB_TOKEN}' : '${env:CMDB_TOKEN}';
  const headers = oauth ? {} : { headers: { Authorization: 'Bearer ' + variable } };
  const snippet = client === 'Codex'
    ? ['[mcp_servers.cmdb]', 'url = "' + url + '"', 'enabled = true', ...oauth ? [] : ['bearer_token_env_var = "CMDB_TOKEN"']].join('\n')
    : JSON.stringify({ [vscode ? 'servers' : 'mcpServers']: { cmdb: {
        ...(client === 'Cursor' ? {} : { type: 'http' }), url, ...headers
    } } }, null, 2);
  const paths: Record<string,string> = {
    Codex: '.codex/config.toml', 'Claude Code': '.mcp.json', Cursor: '.cursor/mcp.json', 'VS Code': '.vscode/mcp.json'
  };
  const add = client === 'Codex'
    ? 'codex mcp add cmdb --url ' + url
    : 'claude mcp add --scope user --transport http cmdb ' + url;
  const login = (client === 'Codex' ? 'codex' : 'claude') + ' mcp login cmdb' + (remote ? ' --no-browser' : '');
  const config = <>
    <Typography.Paragraph>
      {paths[client] ? <>合并至 <code>{paths[client]}</code>，替换旧的 cmdb 条目。</> : '请按客户端文档调整字段和环境变量语法。'}
    </Typography.Paragraph>
    <CopyBlock value={snippet} />
  </>;
  return <>
    <Space wrap style={{ marginBottom: 16 }}>
      <Select style={{ width: 160 }} aria-label="客户端" value={client} onChange={setClient}
        options={[...Object.keys(paths), '通用 JSON'].map(value => ({ value }))} />
      <Segmented aria-label="运行环境" options={['本机桌面', 'SSH 远程', '自动化']} value={mode} onChange={setMode} />
    </Space>
    {!oauth ? <>
      <Typography.Paragraph>
        在「Token 管理」创建专用 Bearer Token，或向管理员申请。启动客户端前通过密钥管理器注入环境变量 <code>CMDB_TOKEN</code>，无需 OAuth 登录。请勿将明文令牌写入配置文件。
      </Typography.Paragraph>
      {config}
    </> : <>
      {cli ? <>
        <Typography.Text strong>在{remote ? '远程' : '本机'}项目目录添加服务</Typography.Text>
        <CopyBlock value={add} />
        <Typography.Text strong>登录 CMDB（已完成授权可跳过）</Typography.Text>
        <CopyBlock value={login} />
      </> : config}
      {remote ? <>
        {!cli && <Typography.Paragraph>客户端需支持 OAuth 动态注册和手动粘贴回调地址。仅支持本机回调时，请选择「自动化」使用 Token。</Typography.Paragraph>}
        <ol>
          <li>若添加时自动进入本机授权，请退出等待并执行上方登录命令。在可访问 CMDB 的浏览器打开本人终端给出的链接。</li>
          <li>使用 Authelia 登录，核对客户端和权限，选择「远程终端授权」。</li>
          <li>复制页面提供的完整回调地址，在 <strong>60 秒内</strong>粘贴到发起登录的远程终端提示处，按回车完成授权。超时请重新登录。</li>
        </ol>
      </> : <Typography.Paragraph>
        {!cli && '客户端需支持 OAuth 动态注册和本机回调。请在客户端中连接 cmdb。'}
        在本机浏览器使用 Authelia 登录，核对客户端和权限后授权，等待浏览器自动回调。
      </Typography.Paragraph>}
      {cli && <details><summary style={{ cursor: 'pointer' }}>手动配置（替代添加服务命令）</summary>{config}</details>}
    </>}
  </>;
}

function Probe({ issued }: { issued?: { token: string; item: Token } }) {
  const [value, setValue] = useState('');
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [role, setRole] = useState<Role>();
  const [tools, setTools] = useState<string[]>();
  async function test() {
    setBusy(true); setTools(undefined); setError('');
    try {
      const result = await fetch('/mcp', {
        method: 'POST', credentials: 'omit', mode: 'same-origin', redirect: 'error', signal: AbortSignal.timeout(10000),
        headers: { Authorization: 'Bearer ' + (issued?.token || value.trim()), Accept: 'application/json, text/event-stream', 'Content-Type': 'application/json' },
        body: JSON.stringify({ jsonrpc: '2.0', id: 1, method: 'tools/list', params: {} })
      });
      if (!result.ok) throw new Error(result.status === 401 ? '令牌无效、已过期或已停用。' : '连接失败，HTTP ' + result.status);
      const list = (await result.json()).result?.tools;
      if (!Array.isArray(list)) throw new Error('未收到 MCP 工具列表。');
      const granted = result.headers.get('X-CMDB-Role');
      setRole(granted === 'reader' || granted === 'editor' ? granted : issued?.item.role);
      setTools(list.map(t => t.name));
    } catch (e) { setError(errorText(e)); }
    finally { setBusy(false); setValue(''); }
  }
  return <Space direction="vertical" style={{ width: '100%' }}>
    <Space.Compact style={{ width: '100%' }}>
      {!issued && <Input.Password placeholder="粘贴 MCP Token，仅发送到本站" autoComplete="off" disabled={busy} value={value}
        onChange={e => { setValue(e.target.value); setError(''); setTools(undefined); }} />}
      <Button loading={busy} disabled={!issued && !value.trim()} onClick={test}>测试连接</Button>
    </Space.Compact>
    {error && <Alert type="error" message={error} showIcon />}
    {tools && <details><summary style={{cursor: 'pointer'}}>连接成功{role ? ' · ' + roleName(role) : ''} · 查看 {tools.length} 个工具</summary>
      {tools.map(t => <Tag key={t}>{t}</Tag>)}</details>}
  </Space>;
}

function Management() {
  const [registry, setRegistry] = useState<Registry>();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState('');
  const [creating, setCreating] = useState(false);
  const [issued, setIssued] = useState<{token: string; item: Token}>();
  const sequence = useRef(0);
  async function refresh() {
    const id = ++sequence.current;
    setError('');
    try {
      const { data } = await request<Registry>(endpoint);
      if (id === sequence.current) setRegistry(data);
    } catch (e) { if (id === sequence.current) setError(errorText(e)); }
  }
  useEffect(() => { void refresh(); }, []);
  async function change(path: string, body = {}) {
    setBusy(true); setError('');
    try {
      const { data } = await post<{token: string; item: Token}>(path, body);
      if (path === endpoint) { setCreating(false); setIssued(data); }
      await refresh();
    } catch (e) { setError(errorText(e) + ' 请刷新列表核对结果。'); }
    finally { setBusy(false); }
  }
  return <>
    <Space wrap>
      <Button type="primary" icon={<PlusOutlined />} disabled={busy} onClick={() => setCreating(true)}>创建 Token</Button>
      <Button disabled={busy} onClick={refresh}>刷新</Button>
      <Typography.Text type="secondary">仅用于 MCP，按全库角色授权。</Typography.Text>
    </Space>
    {error && <Alert message={error} type="error" showIcon />}
    <List loading={!registry && !error} dataSource={registry?.tokens ?? []} locale={{emptyText:'还没有创建 Token'}}
      renderItem={t => <List.Item>
        <Space direction="vertical">
          <Space wrap><strong>{t.name}</strong><Tag>{roleName(t.role)}</Tag><Tag color={t.status === 'active' ? 'green' : undefined}>{status[t.status]}</Tag></Space>
          <Typography.Text type="secondary">{t.created_by} 创建于 {date(t.created_at)} · {t.expires_at ? date(t.expires_at) + ' 到期' : '永久'} · {t.last_used_at ? '最后使用 ' + date(t.last_used_at) : '未使用'}</Typography.Text>
          <Space wrap><Typography.Text code>{t.id}</Typography.Text>
            {(t.status === 'active' || t.status === 'disabled') && <Button size="small" disabled={busy}
              onClick={() => change(endpoint + '/' + encodeURIComponent(t.id) + (t.status === 'active' ? '/disable' : '/enable'))}>{t.status === 'active' ? '禁用' : '启用'}</Button>}
            {t.status !== 'revoked' && <Popconfirm title="撤销后无法恢复，确认撤销？" onConfirm={() => change(endpoint + '/' + encodeURIComponent(t.id) + '/revoke')}>
              <Button danger size="small" disabled={busy}>撤销</Button>
            </Popconfirm>}
          </Space>
        </Space>
      </List.Item>} />
    <Divider orientation="left">近期操作</Divider>
    <List size="small" dataSource={registry?.audit ?? []} renderItem={e => <List.Item>{date(e.at)} · {e.actor} · {e.action} · {e.id}</List.Item>} />
    <Modal title="创建 MCP Token" open={creating} onCancel={() => !busy && setCreating(false)} destroyOnClose footer={null}>
      <Form layout="vertical" initialValues={{role:'reader',days:30}} onFinish={v => change(endpoint,v)}>
        <Form.Item name="name" label="名称" rules={[{required:true,whitespace:true,message:'请输入名称'}]}><Input maxLength={60} placeholder="例如 PAI-Rec 测试环境" /></Form.Item>
        <Form.Item name="role" label="权限"><Select options={[{value:'reader',label:'只读'},{value:'editor',label:'读写'}]} /></Form.Item>
        <Form.Item name="days" label="有效期"><Select options={[1,7,30,90,365,0].map(value => ({value,label:value ? value + ' 天' : '永久'}))} /></Form.Item>
        {error && <Alert type="error" message={error} />}
        <Button loading={busy} type="primary" htmlType="submit">创建</Button>
      </Form>
    </Modal>
    <Modal title="请立即保存 Token" open={!!issued} destroyOnClose maskClosable={false} keyboard={false} closable={false}
      footer={<Button type="primary" onClick={() => setIssued(undefined)}>已保存，关闭</Button>}>
      {issued && <>
        <Alert type="warning" showIcon message="明文仅显示一次。关闭后无法再次查看。" />
        <Typography.Paragraph style={{overflowWrap:'anywhere',marginTop:16}} copyable>{issued.token}</Typography.Paragraph>
        <Probe issued={issued} />
      </>}
    </Modal>
  </>;
}

export default function MCPAccess({admin}: {admin: boolean}) {
  const [open, setOpen] = useState(false);
  return <>
    <Button icon={<ApiOutlined />} onClick={() => setOpen(true)}>MCP 接入</Button>
    <Drawer width="min(660px, 100vw)" title="MCP 接入" open={open} onClose={() => setOpen(false)} destroyOnClose>
      <Typography.Text code copyable>{location.origin + '/mcp'}</Typography.Text>
      <Tabs destroyInactiveTabPane items={[
        {key:'guide',label:'客户端配置',children:<><Guide /><Divider orientation="left">Bearer Token 测试</Divider><Probe /></>},
        {key:'token',label:'Token 管理',children:admin ? <Management /> : <Alert type="info" showIcon message="仅 Authelia 管理员可创建和管理 Token。"/>}
      ]} />
    </Drawer>
  </>;
}
