const state = { nodes: [], mappings: [] };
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

function showToast(message) {
  const toast = $('toast');
  toast.textContent = message;
  toast.classList.remove('hidden');
  clearTimeout(showToast.timer);
  showToast.timer = setTimeout(() => toast.classList.add('hidden'), 3200);
}

function showLogin() {
  $('login-view').classList.remove('hidden');
  $('app-view').classList.add('hidden');
}

function showApp() {
  $('login-view').classList.add('hidden');
  $('app-view').classList.remove('hidden');
  navigate(location.hash.slice(1) || 'overview');
  refresh();
}

const sections = {
  overview: { title: '总览', crumb: 'OVERVIEW' },
  nodes: { title: '上游节点', crumb: 'NODES' },
  mappings: { title: '出口映射', crumb: 'MAPPINGS' },
  client: { title: '小鸡接入', crumb: 'CLIENT' },
};

function navigate(section) {
  if (!sections[section]) section = 'overview';
  for (const name of Object.keys(sections)) {
    $(`section-${name}`).classList.toggle('hidden', name !== section);
    document.querySelector(`[data-section="${name}"]`)?.classList.toggle('active', name === section);
  }
  $('page-title').textContent = sections[section].title;
  $('crumb').textContent = `CONTROL / ${sections[section].crumb}`;
  history.replaceState(null, '', `#${section}`);
  if (section === 'client') loadInstaller();
}

function fmtTime(value) {
  if (!value || String(value).startsWith('0001-')) return '未检测';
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
  const note = node.speed_error ? `<div class="error-detail" title="${esc(node.speed_error)}">测速失败</div>` : '';
  return value + note;
}

async function refresh() {
  try {
    const data = await api('/api/admin/summary');
    state.nodes = data.nodes || [];
    state.mappings = data.mappings || [];
    renderOverview(data);
    renderNodes();
    renderMappings();
  } catch (error) {
    if (error.status === 401) showLogin();
    else showToast(`刷新失败：${error.message}`);
  }
}

function renderOverview(data) {
  $('stat-nodes').textContent = data.node_count ?? state.nodes.length;
  $('stat-healthy').textContent = data.healthy_nodes ?? 0;
  $('stat-mappings').textContent = data.mapping_count ?? state.mappings.length;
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
        <button class="small-action" type="button" data-test-node="${esc(n.id)}">检测 / 测速</button>
        <button class="small-action" type="button" data-toggle-node="${esc(n.id)}" data-enabled="${n.enabled}">${n.enabled ? '停用' : '启用'}</button>
        <button class="small-action danger-action" type="button" data-delete-node="${esc(n.id)}">删除</button>
      </td>
    </tr>`).join('');
  $('nodes-empty').classList.toggle('hidden', state.nodes.length > 0);
}

function nodeName(id) {
  return state.nodes.find((n) => n.id === id)?.name || id;
}

function renderMappings() {
  $('mappings-grid').innerHTML = state.mappings.map((m) => {
    const chips = (m.node_ids || []).map((id) => {
      const node = state.nodes.find((n) => n.id === id);
      const off = node && !node.enabled;
      return `<span class="node-chip"><span class="online-dot${off ? ' off' : ''}"></span>${esc(nodeName(id))}${off ? '（已停用）' : ''}</span>`;
    }).join('');
    return `<article class="mapping-card">
      <div class="mapping-top"><div class="map-icon">▤</div><span class="badge good">已启用</span></div>
      <h3>${esc(m.name)}</h3>
      <p class="subtle">${esc(m.id)} · ${(m.node_ids || []).length} 个出口节点</p>
      <div class="map-endpoint"><span>宿主机监听端口</span><code>:${esc(m.port)}</code></div>
      <div class="map-cred"><span>代理认证</span><code>${esc(m.username)}</code> / <code>${esc(m.password)}</code></div>
      <div class="map-node-list">${chips}</div>
      <div class="map-footer"><span>SOCKS5 / HTTP CONNECT</span><button class="small-action danger-action" type="button" data-delete-map="${esc(m.id)}">删除映射</button></div>
    </article>`;
  }).join('');
  $('mappings-empty').classList.toggle('hidden', state.mappings.length > 0);
}

function showInstaller(result) {
  const command = result.install_command || '';
  $('install-command').textContent = command || '当前无法生成安装命令';
  $('token-warning').textContent = result.warning || '';
  $('token-warning').classList.toggle('hidden', !result.warning);
  $('copy-command').disabled = !command;
}

async function loadInstaller() {
  try {
    showInstaller(await api('/api/admin/token'));
  } catch (error) {
    if (error.status === 401) showLogin();
    else showToast(`无法读取安装命令：${error.message}`);
  }
}

async function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    try { await navigator.clipboard.writeText(text); return true; } catch { /* fall through */ }
  }
  const area = document.createElement('textarea');
  area.value = text;
  area.setAttribute('readonly', '');
  area.className = 'copy-helper';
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
    showApp();
  } catch (error) {
    $('login-error').textContent = error.message;
  }
});

$('logout').addEventListener('click', async () => {
  try { await api('/api/logout', { method: 'POST' }); } catch { /* ignore */ }
  showLogin();
});

$('refresh-all').addEventListener('click', refresh);
document.querySelectorAll('[data-section]').forEach((a) => a.addEventListener('click', (event) => {
  event.preventDefault();
  navigate(a.dataset.section);
}));
document.querySelectorAll('[data-goto]').forEach((a) => a.addEventListener('click', () => navigate(a.dataset.goto)));

$('add-node-open').addEventListener('click', () => {
  $('node-error').textContent = '';
  $('node-dialog').showModal();
});

$('add-map-open').addEventListener('click', () => {
  $('mapping-error').textContent = '';
  const enabledNodes = state.nodes.filter((n) => n.enabled);
  if (state.nodes.length === 0) {
    $('node-checkboxes').innerHTML = '<p class="muted">请先添加并启用上游节点。</p>';
  } else {
    $('node-checkboxes').innerHTML = state.nodes.map((n) => `
      <label class="check-row">
        <input type="checkbox" value="${esc(n.id)}" ${n.enabled ? '' : 'disabled'}>
        <span><strong>${esc(n.name)}</strong><small>${esc(n.type.toUpperCase())} · ${esc(n.address)}${n.enabled ? '' : ' · 已停用，不能加入'}</small></span>
      </label>`).join('') + (enabledNodes.length === 0 ? '<p class="muted">没有已启用的节点，请先启用至少一个。</p>' : '');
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
    showToast('节点已添加，可点击“检测 / 测速”验证出口');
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
  try {
    await api('/api/admin/mappings', { method: 'POST', body: JSON.stringify({ name: data.get('name'), port, node_ids: nodeIds }) });
    $('mapping-dialog').close();
    form.reset();
    await refresh();
    showToast('映射已创建并开始监听');
  } catch (error) {
    $('mapping-error').textContent = error.message;
  }
});

document.addEventListener('click', async (event) => {
  const testButton = event.target.closest('[data-test-node]');
  const toggleButton = event.target.closest('[data-toggle-node]');
  const deleteNodeButton = event.target.closest('[data-delete-node]');
  const deleteMapButton = event.target.closest('[data-delete-map]');

  if (testButton) {
    testButton.disabled = true;
    const label = testButton.textContent;
    testButton.textContent = '检测中…';
    try {
      const out = await api(`/api/admin/nodes/test?id=${encodeURIComponent(testButton.dataset.testNode)}`, { method: 'POST', body: '{}' });
      await refresh();
      if (out.ok) {
        const speed = out.mbps ? ` · ${Number(out.mbps).toFixed(1)} Mbps` : (out.speed_error ? ' · 测速失败' : '');
        showToast(`出口 ${out.exit_ip} · ${out.latency_ms} ms${speed}`);
      } else {
        showToast(`检测失败：${out.error}`);
      }
    } catch (error) {
      showToast(`检测失败：${error.message}`);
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
      showToast(enabled ? '节点已停用' : '节点已启用');
    } catch (error) {
      showToast(error.message);
    }
    return;
  }

  if (deleteNodeButton && confirm('确定删除此节点？仍被映射引用时服务端会拒绝删除。')) {
    try {
      await api(`/api/admin/nodes?id=${encodeURIComponent(deleteNodeButton.dataset.deleteNode)}`, { method: 'DELETE' });
      await refresh();
      showToast('节点已删除');
    } catch (error) {
      showToast(error.message);
    }
    return;
  }

  if (deleteMapButton && confirm('确定删除此出口映射？对应宿主机监听端口会被关闭，已安装客户端需要重新选择映射。')) {
    try {
      await api(`/api/admin/mappings?id=${encodeURIComponent(deleteMapButton.dataset.deleteMap)}`, { method: 'DELETE' });
      await refresh();
      showToast('映射已删除');
    } catch (error) {
      showToast(error.message);
    }
  }
});

$('copy-command').addEventListener('click', async () => {
  const command = $('install-command').textContent;
  if (!command || $('copy-command').disabled) return;
  showToast((await copyText(command)) ? '安装命令已复制' : '复制失败，请手动选择命令');
});

$('rotate-token').addEventListener('click', async () => {
  if (!confirm('轮换令牌会立即使已安装客户端无法拉取映射或重新配置，确定继续？')) return;
  try {
    const result = await api('/api/admin/token', { method: 'POST', body: '{}' });
    showInstaller(result);
    showToast('令牌已轮换，请用新命令重新配置客户端');
  } catch (error) {
    showToast(error.message);
  }
});

window.addEventListener('hashchange', () => navigate(location.hash.slice(1)));

(async () => {
  try {
    const data = await api('/api/admin/summary');
    $('login-view').classList.add('hidden');
    $('app-view').classList.remove('hidden');
    state.nodes = data.nodes || [];
    state.mappings = data.mappings || [];
    navigate(location.hash.slice(1) || 'overview');
    renderOverview(data);
    renderNodes();
    renderMappings();
  } catch {
    showLogin();
  }
})();
