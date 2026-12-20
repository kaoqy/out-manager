const state = { nodes: [], mappings: [], clients: [], defaultMapping: '', version: '', install: null };
const $ = (id) => document.getElementById(id);

async function api(path, options = {}) {
  const headers = { ...(options.body ? { 'Content-Type': 'application/json' } : {}), ...(options.headers || {}) };
  const response = await fetch(path, { credentials: 'same-origin', ...options, headers });
  const text = await response.text();
  let data = null;
  try { data = text ? JSON.parse(text) : null; } catch { data = text; }
  if (!response.ok) {
    const message = typeof data === 'string' && data.trim() ? data.trim() : (data && data.error) || response.statusText || '请求失败';
    const error = new Error(message);
    error.status = response.status;
    throw error;
  }
  return data;
}

function esc(value) {
  return String(value ?? '').replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
}

function toast(message) {
  const el = $('toast');
  el.textContent = message;
  el.classList.remove('hidden');
  clearTimeout(toast.timer);
  toast.timer = setTimeout(() => el.classList.add('hidden'), 3200);
}

function showLogin() {
  $('login-view').classList.remove('hidden');
  $('app-view').classList.add('hidden');
}

const sections = {
  overview: { title: '总览', crumb: 'CONTROL / OVERVIEW' },
  nodes: { title: '上游节点', crumb: 'CONTROL / NODES' },
  mappings: { title: '出口映射', crumb: 'CONTROL / MAPPINGS' },
  clients: { title: '客户端', crumb: 'CONTROL / CLIENTS' },
};

function navigate(section) {
  if (!sections[section]) section = 'overview';
  for (const name of Object.keys(sections)) {
    $(`section-${name}`).classList.toggle('hidden', name !== section);
    document.querySelector(`[data-section="${name}"]`)?.classList.toggle('active', name === section);
  }
  $('page-title').textContent = sections[section].title;
  $('crumb').textContent = sections[section].crumb;
  history.replaceState(null, '', `#${section}`);
}

function fmtTime(value) {
  if (!value || String(value).startsWith('0001-')) return '—';
  try {
    return new Intl.DateTimeFormat('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }).format(new Date(value));
  } catch { return '—'; }
}

function statusBadge(node) {
  if (!node.enabled) return '<span class="badge neutral">已停用</span>';
  if (node.last_error) return '<span class="badge bad">检测失败</span>';
  if (node.exit_ip) return '<span class="badge good">可用</span>';
  return '<span class="badge neutral">待检测</span>';
}

function speedCell(node) {
  const value = node.mbps ? `${Number(node.mbps).toFixed(1)} Mbps` : '—';
  return value + (node.speed_error ? `<div class="error-detail" title="${esc(node.speed_error)}">测速失败</div>` : '');
}

async function refresh() {
  try {
    const data = await api('/api/admin/summary');
    state.nodes = data.nodes || [];
    state.mappings = data.mappings || [];
    state.clients = data.clients || [];
    state.defaultMapping = data.default_mapping || '';
    state.version = data.version || '';
    renderAll(data);
    await loadInstall();
  } catch (error) {
    if (error.status === 401) showLogin();
    else toast(`刷新失败：${error.message}`);
  }
}

function renderAll(data) {
  $('app-version').textContent = state.version ? `v${state.version}` : 'v0.1.1';
  renderStats(data);
  renderDefaultExit();
  renderOverviewNodes();
  renderNodes();
  renderMappings();
  renderClients();
}

function renderStats(data) {
  $('stat-nodes').textContent = data.node_count ?? state.nodes.length;
  $('stat-healthy').textContent = data.healthy_nodes ?? 0;
  $('stat-mappings').textContent = data.mapping_count ?? state.mappings.length;
  $('stat-clients').textContent = data.client_count ?? state.clients.length;
}

function renderDefaultExit() {
  const box = $('default-exit');
  const m = state.mappings.find((x) => x.id === state.defaultMapping);
  if (m) {
    box.innerHTML = `<span class="tag">默认出口</span><strong>${esc(m.name)}</strong><span class="muted">${esc(m.id)} · 端口 :${esc(m.port)}</span><button class="link-btn" data-goto="mappings" type="button">管理映射 →</button>`;
  } else {
    box.innerHTML = '<span class="tag">默认出口</span><span class="muted">尚未设置。到「出口映射」中把某个映射设为默认，客户端安装时按回车即可使用它。</span><button class="link-btn" data-goto="mappings" type="button">去设置 →</button>';
  }
}

function renderOverviewNodes() {
  $('overview-nodes').innerHTML = state.nodes.slice(0, 6).map((n) => `
    <tr>
      <td><strong>${esc(n.name)}</strong><div class="subtle">${esc(n.id)}</div></td>
      <td><span class="type-pill">${esc(n.type.toUpperCase())}</span> <span class="subtle">${esc(n.address)}</span></td>
      <td class="mono">${esc(n.exit_ip || '—')}</td>
      <td>${n.latency_ms ? `${n.latency_ms} ms` : '—'}</td>
      <td>${speedCell(n)}</td>
      <td>${fmtTime(n.checked_at)}</td>
      <td>${statusBadge(n)}${n.last_error ? `<div class="error-detail">${esc(n.last_error)}</div>` : ''}</td>
    </tr>`).join('');
  $('overview-empty').classList.toggle('hidden', state.nodes.length > 0);
}

function renderNodes() {
  $('nodes-body').innerHTML = state.nodes.map((n) => `
    <tr>
      <td><strong>${esc(n.name)}</strong><div class="subtle">${esc(n.id)}</div></td>
      <td><span class="type-pill">${esc(n.type.toUpperCase())}</span></td>
      <td class="mono">${esc(n.address)}</td>
      <td class="mono">${esc(n.exit_ip || '—')}</td>
      <td>${n.latency_ms ? `${n.latency_ms} ms` : '—'}</td>
      <td>${speedCell(n)}</td>
      <td>${statusBadge(n)}${n.last_error ? `<div class="error-detail">${esc(n.last_error)}</div>` : ''}</td>
      <td class="align-right">
        <button class="small-btn" type="button" data-test-node="${esc(n.id)}">检测 / 测速</button>
        <button class="small-btn" type="button" data-toggle-node="${esc(n.id)}" data-enabled="${n.enabled}">${n.enabled ? '停用' : '启用'}</button>
        <button class="small-btn danger" type="button" data-delete-node="${esc(n.id)}">删除</button>
      </td>
    </tr>`).join('');
  $('nodes-empty').classList.toggle('hidden', state.nodes.length > 0);
}

function nodeName(id) {
  return state.nodes.find((n) => n.id === id)?.name || id;
}

function renderMappings() {
  $('mappings-grid').innerHTML = state.mappings.map((m) => {
    const isDefault = m.id === state.defaultMapping;
    const chips = (m.node_ids || []).map((id) => {
      const node = state.nodes.find((n) => n.id === id);
      const off = node && !node.enabled;
      return `<span class="node-chip">${esc(nodeName(id))}${off ? '（已停用）' : ''}</span>`;
    }).join('');
    return `<article class="mapping-card${isDefault ? ' is-default' : ''}">
      <div class="mapping-top">
        <p class="map-title">${esc(m.name)}</p>
        ${isDefault ? '<span class="badge default">默认</span>' : `<button class="small-btn" type="button" data-default-map="${esc(m.id)}">设为默认</button>`}
      </div>
      <div class="mapping-kv"><span>监听端口</span><code>:${esc(m.port)}</code></div>
      <div class="mapping-kv"><span>代理认证</span><code>${esc(m.username)} / ${esc(m.password)}</code></div>
      <div class="node-chips">${chips}</div>
      <div class="mapping-kv"><span>${esc(m.id)} · ${(m.node_ids || []).length} 个出口节点</span><button class="small-btn danger" type="button" data-delete-map="${esc(m.id)}">删除映射</button></div>
    </article>`;
  }).join('');
  $('mappings-empty').classList.toggle('hidden', state.mappings.length > 0);
}

function renderClients() {
  $('clients-body').innerHTML = state.clients.map((c) => {
    const m = state.mappings.find((x) => x.id === c.mapping_id);
    const exit = c.mapping_id ? `${m ? esc(m.name) : '—'} <span class="subtle">${esc(c.mapping_id)}</span>` : '—';
    return `<tr>
      <td><strong>${esc(c.name)}</strong><div class="subtle">${esc(c.id)}</div></td>
      <td class="mono">${esc(c.address || '—')}</td>
      <td class="client-arch">${esc(c.arch || '—')}</td>
      <td>${esc(c.mode || '—')}</td>
      <td>${exit}</td>
      <td class="client-arch">${esc(c.version || '—')}</td>
      <td>${fmtTime(c.last_seen)}</td>
      <td class="align-right"><button class="small-btn danger" type="button" data-delete-client="${esc(c.id)}">删除</button></td>
    </tr>`;
  }).join('');
  $('clients-empty').classList.toggle('hidden', state.clients.length > 0);
}

function showInstaller(result) {
  const command = result.install_command || '';
  $('install-command').textContent = command || '当前无法生成安装命令';
  $('token-warning').textContent = result.warning || '';
  $('token-warning').classList.toggle('hidden', !result.warning);
  $('copy-command').disabled = !command;
}

async function loadInstall() {
  try {
    showInstaller(await api('/api/admin/token'));
  } catch (error) {
    if (error.status === 401) showLogin();
  }
}

async function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    try { await navigator.clipboard.writeText(text); return true; } catch { /* fall through */ }
  }
  const area = document.createElement('textarea');
  area.value = text;
  area.setAttribute('readonly', '');
  area.style.position = 'fixed';
  area.style.opacity = '0';
  document.body.appendChild(area);
  area.select();
  let ok = false;
  try { ok = document.execCommand('copy'); } catch { ok = false; }
  area.remove();
  return ok;
}

$('login-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  $('login-error').textContent = '';
  const form = event.currentTarget;
  const data = Object.fromEntries(new FormData(form));
  try {
    await api('/api/login', { method: 'POST', body: JSON.stringify(data) });
    form.reset();
    $('login-view').classList.add('hidden');
    $('app-view').classList.remove('hidden');
    navigate(location.hash.slice(1) || 'overview');
    await refresh();
  } catch (error) {
    $('login-error').textContent = error.message;
  }
});

$('logout').addEventListener('click', async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch { /* ignore */ }
  showLogin();
});

document.querySelectorAll('[data-section]').forEach((a) => a.addEventListener('click', (event) => {
  event.preventDefault();
  navigate(a.dataset.section);
}));
document.addEventListener('click', (event) => {
  const go = event.target.closest('[data-goto]');
  if (go) { navigate(go.dataset.goto); }
});

$('add-node-open').addEventListener('click', () => { $('node-error').textContent = ''; $('node-dialog').showModal(); });

$('add-map-open').addEventListener('click', () => {
  $('mapping-error').textContent = '';
  if (state.nodes.length === 0) {
    $('node-checkboxes').innerHTML = '<p class="muted">请先添加并启用上游节点。</p>';
  } else {
    $('node-checkboxes').innerHTML = state.nodes.map((n) => `
      <label class="check-row">
        <input type="checkbox" value="${esc(n.id)}" ${n.enabled ? '' : 'disabled'}>
        <span><strong>${esc(n.name)}</strong><small>${esc(n.type.toUpperCase())} · ${esc(n.address)}${n.enabled ? '' : ' · 已停用，不能加入'}</small></span>
      </label>`).join('');
  }
  $('mapping-dialog').showModal();
});

document.querySelectorAll('[data-close]').forEach((button) => button.addEventListener('click', () => {
  $(button.dataset.close).close();
}));

$('node-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const data = Object.fromEntries(new FormData(form));
  try {
    await api('/api/admin/nodes', { method: 'POST', body: JSON.stringify(data) });
    $('node-dialog').close();
    form.reset();
    await refresh();
    toast('节点已添加，可点击「检测 / 测速」验证出口');
  } catch (error) {
    $('node-error').textContent = error.message;
  }
});

$('mapping-form').addEventListener('submit', async (event) => {
  event.preventDefault();
  const form = event.currentTarget;
  const data = new FormData(form);
  const rawPort = String(data.get('port') || '').trim();
  const port = rawPort === '' ? 0 : Number(rawPort);
  if (rawPort !== '' && (!Number.isInteger(port) || port < 1024 || port > 65535)) {
    $('mapping-error').textContent = '端口必须为 1024–65535 的整数，或留空自动分配';
    return;
  }
  const nodeIds = [...$('node-checkboxes').querySelectorAll('input:checked')].map((input) => input.value);
  if (nodeIds.length === 0) {
    $('mapping-error').textContent = '请至少选择一个出口节点';
    return;
  }
  try {
    const created = await api('/api/admin/mappings', { method: 'POST', body: JSON.stringify({ name: data.get('name'), port, node_ids: nodeIds }) });
    $('mapping-dialog').close();
    form.reset();
    await refresh();
    if (!state.defaultMapping && created && created.id) {
      try { await api('/api/admin/mappings/default', { method: 'POST', body: JSON.stringify({ id: created.id }) }); await refresh(); } catch { /* ignore */ }
    }
    toast('映射已创建并开始监听');
  } catch (error) {
    $('mapping-error').textContent = error.message;
  }
});

document.addEventListener('click', async (event) => {
  const testButton = event.target.closest('[data-test-node]');
  const toggleButton = event.target.closest('[data-toggle-node]');
  const deleteNodeButton = event.target.closest('[data-delete-node]');
  const deleteMapButton = event.target.closest('[data-delete-map]');
  const defaultMapButton = event.target.closest('[data-default-map]');
  const deleteClientButton = event.target.closest('[data-delete-client]');

  if (testButton) {
    testButton.disabled = true;
    const label = testButton.textContent;
    testButton.textContent = '检测中…';
    try {
      const out = await api(`/api/admin/nodes/test?id=${encodeURIComponent(testButton.dataset.testNode)}`, { method: 'POST', body: '{}' });
      await refresh();
      if (out.ok) {
        const speed = out.mbps ? ` · ${Number(out.mbps).toFixed(1)} Mbps` : (out.speed_error ? ' · 测速失败' : '');
        toast(`出口 ${out.exit_ip} · ${out.latency_ms} ms${speed}`);
      } else {
        toast(`检测失败：${out.error}`);
      }
    } catch (error) {
      toast(`检测失败：${error.message}`);
    } finally {
      testButton.disabled = false;
      testButton.textContent = label;
    }
    return;
  }
  if (toggleButton) {
    const enabled = toggleButton.dataset.enabled === 'true';
    if (enabled && !confirm('停用后，引用该节点的映射将不再通过它转发。继续？')) return;
    try {
      await api('/api/admin/nodes', { method: 'PATCH', body: JSON.stringify({ id: toggleButton.dataset.toggleNode, enabled: !enabled }) });
      await refresh();
      toast(enabled ? '节点已停用' : '节点已启用');
    } catch (error) { toast(error.message); }
    return;
  }
  if (deleteNodeButton && confirm('确定删除此节点？仍被映射引用时服务端会拒绝删除。')) {
    try {
      await api(`/api/admin/nodes?id=${encodeURIComponent(deleteNodeButton.dataset.deleteNode)}`, { method: 'DELETE' });
      await refresh();
      toast('节点已删除');
    } catch (error) { toast(error.message); }
    return;
  }
  if (defaultMapButton) {
    try {
      await api('/api/admin/mappings/default', { method: 'POST', body: JSON.stringify({ id: defaultMapButton.dataset.defaultMap }) });
      await refresh();
      toast('已设为默认出口');
    } catch (error) { toast(error.message); }
    return;
  }
  if (deleteMapButton && confirm('确定删除此出口映射？对应宿主机监听端口会被关闭，已安装客户端需要重新选择映射。')) {
    try {
      await api(`/api/admin/mappings?id=${encodeURIComponent(deleteMapButton.dataset.deleteMap)}`, { method: 'DELETE' });
      await refresh();
      toast('映射已删除');
    } catch (error) { toast(error.message); }
    return;
  }
  if (deleteClientButton && confirm('确定删除这条客户端记录？删除后客户端再次启动还会重新注册。')) {
    try {
      await api(`/api/admin/clients?id=${encodeURIComponent(deleteClientButton.dataset.deleteClient)}`, { method: 'DELETE' });
      await refresh();
      toast('客户端已删除');
    } catch (error) { toast(error.message); }
  }
});

$('copy-command').addEventListener('click', async () => {
  const command = $('install-command').textContent;
  if (!command || $('copy-command').disabled) return;
  toast((await copyText(command)) ? '安装命令已复制' : '复制失败，请手动选择命令');
});

$('rotate-token').addEventListener('click', async () => {
  if (!confirm('轮换令牌会立即使已安装客户端无法拉取映射或重新配置，确定继续？')) return;
  try {
    const result = await api('/api/admin/token', { method: 'POST', body: '{}' });
    showInstaller(result);
    toast('令牌已轮换，请用新命令重新配置客户端');
  } catch (error) { toast(error.message); }
});

window.addEventListener('hashchange', () => navigate(location.hash.slice(1)));

(async () => {
  try {
    const data = await api('/api/admin/summary');
    $('login-view').classList.add('hidden');
    $('app-view').classList.remove('hidden');
    state.nodes = data.nodes || [];
    state.mappings = data.mappings || [];
    state.clients = data.clients || [];
    state.defaultMapping = data.default_mapping || '';
    state.version = data.version || '';
    navigate(location.hash.slice(1) || 'overview');
    renderAll(data);
    await loadInstall();
  } catch {
    showLogin();
  }
})();
