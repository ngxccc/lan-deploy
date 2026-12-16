(() => {
  'use strict';

  const state = {
    snapshot: null,
    configDirty: false,
    draftDisks: Object.create(null),
    draftHosts: Object.create(null),
    prevClientStates: Object.create(null),
    lastPostInstallKey: '',
    lastPostInstallCatalogKey: '',
    eventSource: null,
  };

  const els = {
    serverAddr: document.getElementById('server-addr'),
    dhcpBadge: document.getElementById('dhcp-badge'),
    pxeDot: document.getElementById('pxe-dot'),
    pxeStatus: document.getElementById('pxe-status'),
    slotsCounter: document.getElementById('slots-counter'),
    sseDot: document.getElementById('sse-dot'),
    sseStatus: document.getElementById('sse-status'),

    configForm: document.getElementById('config-form'),
    configDirtyBadge: document.getElementById('config-dirty-badge'),
    cfgImage: document.getElementById('cfg-image'),
    imageWarning: document.getElementById('image-warning'),
    cfgLayout: document.getElementById('cfg-layout'),
    cfgCSize: document.getElementById('cfg-csize'),
    cfgConcurrency: document.getElementById('cfg-concurrency'),
    cfgPostAction: document.getElementById('cfg-post-action'),
    cfgScaleDown: document.getElementById('cfg-scaledown'),
    cfgSyncRTC: document.getElementById('cfg-sync-rtc'),
    cfgAssignHost: document.getElementById('cfg-assign-host'),
    cfgHostPrefix: document.getElementById('cfg-host-prefix'),
    cfgHostStart: document.getElementById('cfg-host-start'),
    cfgPiEnabled: document.getElementById('cfg-pi-enabled'),
    piFields: document.getElementById('pi-fields'),
    piPostActionWarn: document.getElementById('pi-postaction-warn'),
    cfgPiHook: document.getElementById('cfg-pi-hook'),
    cfgPiNIC: document.getElementById('cfg-pi-nic'),
    cfgPiDriverPack: document.getElementById('cfg-pi-driver-pack'),
    cfgPiTool: document.getElementById('cfg-pi-tool'),
    cfgPiScripts: document.getElementById('cfg-pi-scripts'),
    cfgPiReboot: document.getElementById('cfg-pi-reboot'),
    cfgPiKeep: document.getElementById('cfg-pi-keep'),
    cfgAutoApprove: document.getElementById('cfg-auto-approve'),
    autoApproveHint: document.getElementById('auto-approve-hint'),
    safetyBox: document.querySelector('.safety-box'),
    configFeedback: document.getElementById('config-feedback'),

    pluginList: document.getElementById('plugin-list'),
    winpeList: document.getElementById('winpe-list'),
    postInstallSummary: document.getElementById('postinstall-summary'),

    clientStats: document.getElementById('client-stats'),
    clientsTbody: document.getElementById('clients-tbody'),
    btnApproveAll: document.getElementById('btn-approve-all'),
    eventLog: document.getElementById('event-log'),
    btnClearLog: document.getElementById('btn-clear-log'),

    studioShell: document.getElementById('studio-shell'),
    mobileBackdrop: document.getElementById('mobile-backdrop'),
    btnMobileNav: document.getElementById('btn-mobile-nav'),
    btnSidebarCollapse: document.getElementById('btn-sidebar-collapse'),
    btnThemeToggle: document.getElementById('btn-theme-toggle'),
    themeIconSun: document.getElementById('theme-icon-sun'),
    themeIconMoon: document.getElementById('theme-icon-moon'),
    themeLabel: document.getElementById('theme-label'),
    navClientsCount: document.getElementById('nav-clients-count'),
    navConfigDot: document.getElementById('nav-config-dot'),
    headerViewTitle: document.getElementById('header-view-title'),
    headerViewDesc: document.getElementById('header-view-desc'),
    navItems: Array.from(document.querySelectorAll('.nav-item[data-nav]')),
    secClients: document.getElementById('section-clients'),
    secConfig: document.getElementById('section-config'),
    secPlugins: document.getElementById('section-plugins'),
    secLogs: document.getElementById('section-logs'),
    workspaceGrid: document.querySelector('.workspace-grid'),
  };

  const STATE_LABELS = {
    pending_approval: 'Chờ duyệt',
    queued: 'Trong hàng đợi',
    deploying: 'Đang bung ảnh',
    post_deploy: 'Hậu kỳ (BCD/Tên máy)',
    post_install: 'Cài driver (Windows)',
    completed: 'Hoàn tất',
    failed: 'Thất bại',
    rejected: 'Đã từ chối',
  };

  function logEvent(message, level = 'info') {
    const now = new Date();
    const ts = now.toTimeString().slice(0, 8);
    const row = document.createElement('div');
    row.className = 'log-entry';
    row.innerHTML = `<span class="log-time">[${ts}]</span><span class="log-${level}">${escapeHTML(message)}</span>`;
    els.eventLog.appendChild(row);
    while (els.eventLog.children.length > 120) {
      els.eventLog.removeChild(els.eventLog.firstChild);
    }
    els.eventLog.scrollTop = els.eventLog.scrollHeight;
  }

  function escapeHTML(str) {
    return String(str ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;')
      .replace(/'/g, '&#39;');
  }

  function formatBytes(bytes) {
    if (!bytes || bytes <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let v = bytes;
    let idx = 0;
    while (v >= 1000 && idx < units.length - 1) {
      v /= 1000;
      idx++;
    }
    return `${v.toFixed(v >= 100 ? 0 : 1)} ${units[idx]}`;
  }

  function formatRAM(bytes) {
    if (!bytes || bytes <= 0) return '--';
    return `${(bytes / (1024 * 1024 * 1024)).toFixed(1)} GB RAM`;
  }

  function setConfigDirty(dirty) {
    state.configDirty = dirty;
    els.configDirtyBadge.classList.toggle('hidden', !dirty);
    if (els.navConfigDot) {
      els.navConfigDot.classList.toggle('hidden', !dirty);
    }
  }

  function updateImageWarning() {
    if (!state.snapshot) return;
    const selectedName = els.cfgImage.value;
    const img = (state.snapshot.images || []).find((i) => i.name === selectedName);
    if (!img) {
      if ((state.snapshot.images || []).length === 0) {
        els.imageWarning.textContent = 'Thư mục images/ chưa có file ảnh (.tbi, .wim, .img.zst). Hãy chép file ảnh vào images/.';
        els.imageWarning.classList.remove('hidden');
      } else {
        els.imageWarning.classList.add('hidden');
      }
      return;
    }
    if (!img.engine_ready) {
      els.imageWarning.textContent = `Cảnh báo: Engine "${img.engine}" chưa sẵn sàng! Hãy chép binary plugins/terabyte/imagel để bung file ${img.name}.`;
      els.imageWarning.classList.remove('hidden');
    } else {
      els.imageWarning.classList.add('hidden');
    }
  }

  function syncLayoutInputs() {
    const isFullC = els.cfgLayout.value === 'full_c';
    els.cfgCSize.disabled = isFullC;
  }

  function syncHostnameInputs() {
    const enabled = els.cfgAssignHost.checked;
    els.cfgHostPrefix.disabled = !enabled;
    els.cfgHostStart.disabled = !enabled;
  }

  function getSelectedPostInstallScripts() {
    return Array.from(els.cfgPiScripts.querySelectorAll('input[type="checkbox"]:checked'))
      .map((cb) => cb.value)
      .filter(Boolean);
  }

  function syncPostInstallInputs() {
    const enabled = els.cfgPiEnabled.checked;
    const controls = [els.cfgPiHook, els.cfgPiNIC, els.cfgPiDriverPack, els.cfgPiTool, els.cfgPiReboot, els.cfgPiKeep];
    for (const ctrl of controls) {
      ctrl.disabled = !enabled;
    }
    for (const cb of els.cfgPiScripts.querySelectorAll('input[type="checkbox"]')) {
      cb.disabled = !enabled;
    }
    els.piFields.classList.toggle('is-disabled', !enabled);
    const warn = enabled && els.cfgPostAction.value !== 'reboot';
    els.piPostActionWarn.classList.toggle('hidden', !warn);
  }

  function populateSelectOptions(selectEl, items, emptyLabel, selectedValue) {
    selectEl.innerHTML = '';
    const emptyOpt = document.createElement('option');
    emptyOpt.value = '';
    emptyOpt.textContent = emptyLabel;
    selectEl.appendChild(emptyOpt);

    const names = new Set();
    for (const item of items) {
      names.add(item.name);
      const opt = document.createElement('option');
      opt.value = item.name;
      const meta = item.is_archive ? `${formatBytes(item.size_bytes)} • .zip` : 'Thư mục';
      opt.textContent = `${item.name} (${meta})`;
      if (item.notes) opt.title = item.notes;
      selectEl.appendChild(opt);
    }
    if (selectedValue && !names.has(selectedValue)) {
      const missingOpt = document.createElement('option');
      missingOpt.value = selectedValue;
      missingOpt.textContent = `${selectedValue} [CHƯA CÓ TRÊN SERVER]`;
      selectEl.appendChild(missingOpt);
    }
    selectEl.value = selectedValue || '';
  }

  function renderPostInstallConfig(snap) {
    const catalog = snap.post_install || { drivers: [], tools: [], scripts: [] };
    const drivers = catalog.drivers || [];
    const nicZips = drivers.filter((d) => d.is_archive);
    const tools = catalog.tools || [];
    const scripts = catalog.scripts || [];
    const piCfg = (snap.config && snap.config.post_install) || {};

    const selNIC = state.configDirty ? els.cfgPiNIC.value : (piCfg.nic_driver_pack || '');
    const selDriver = state.configDirty ? els.cfgPiDriverPack.value : (piCfg.driver_pack || '');
    const selTool = state.configDirty ? els.cfgPiTool.value : (piCfg.driver_tool || '');
    const selScripts = state.configDirty ? getSelectedPostInstallScripts() : (piCfg.scripts || []);

    const catalogKey = JSON.stringify({ drivers, tools, scripts });
    const renderKey = JSON.stringify({ catalogKey, selNIC, selDriver, selTool, selScripts });
    const shouldRebuild = state.configDirty
      ? catalogKey !== state.lastPostInstallCatalogKey
      : renderKey !== state.lastPostInstallKey;

    if (shouldRebuild) {
      populateSelectOptions(els.cfgPiNIC, nicZips, '-- Không dùng (Windows có sẵn LAN) --', selNIC);
      populateSelectOptions(els.cfgPiDriverPack, drivers, '-- Không chọn --', selDriver);
      populateSelectOptions(els.cfgPiTool, tools, '-- Không chọn (ví dụ: SDIO) --', selTool);

      const selectedSet = new Set(selScripts);
      const knownScriptNames = new Set(scripts.map((s) => s.name));
      const missingScripts = selScripts.filter((name) => name && !knownScriptNames.has(name));

      if (scripts.length === 0 && missingScripts.length === 0) {
        els.cfgPiScripts.innerHTML = '<span class="muted">Chưa có file .ps1, .cmd hoặc .bat trong postinstall/scripts/</span>';
      } else {
        const itemsHTML = scripts.map((s) => {
          const checked = selectedSet.has(s.name) ? 'checked' : '';
          const titleAttr = s.notes ? ` title="${escapeHTML(s.notes)}"` : '';
          return `
            <label class="checkbox-row"${titleAttr}>
              <input type="checkbox" value="${escapeHTML(s.name)}" ${checked}>
              <span class="mono">${escapeHTML(s.name)}</span>
              <span class="muted">(${formatBytes(s.size_bytes)})</span>
            </label>
          `;
        });
        for (const name of missingScripts) {
          itemsHTML.push(`
            <label class="checkbox-row">
              <input type="checkbox" value="${escapeHTML(name)}" checked>
              <span class="mono">${escapeHTML(name)}</span>
              <span class="muted">[CHƯA CÓ TRÊN SERVER]</span>
            </label>
          `);
        }
        els.cfgPiScripts.innerHTML = itemsHTML.join('');
      }
      state.lastPostInstallCatalogKey = catalogKey;
      state.lastPostInstallKey = renderKey;
    }

    if (!state.configDirty) {
      els.cfgPiEnabled.checked = Boolean(piCfg.enabled);
      els.cfgPiHook.value = piCfg.hook || 'runonce';
      els.cfgPiReboot.checked = Boolean(piCfg.reboot_after);
      els.cfgPiKeep.checked = Boolean(piCfg.keep_staged_files);
    }

    const rows = [
      { label: 'Gói driver (postinstall/drivers/)', count: drivers.length },
      { label: 'Công cụ driver / SDIO (postinstall/tools/)', count: tools.length },
      { label: 'Script cài đặt (postinstall/scripts/)', count: scripts.length },
    ];
    els.postInstallSummary.innerHTML = rows.map((r) => `
      <li class="plugin-item">
        <span>${escapeHTML(r.label)}</span>
        <span class="${r.count > 0 ? 'plugin-ok' : 'muted'}">${r.count > 0 ? `${r.count} mục` : 'Trống'}</span>
      </li>
    `).join('');
  }

  function renderTopBar(snap) {
    const ip = snap.server_ip || window.location.hostname;
    const port = snap.http_port || window.location.port || '80';
    els.serverAddr.textContent = `${ip}:${port}`;

    const isProxy = snap.dhcp_mode !== 'standalone';
    els.dhcpBadge.textContent = isProxy ? 'ProxyDHCP' : 'Standalone DHCP';
    els.dhcpBadge.className = `badge ${isProxy ? 'badge-proxy' : 'badge-standalone'}`;

    els.pxeDot.className = `status-dot ${snap.pxe_active ? 'dot-on' : 'dot-off'}`;
    els.pxeStatus.textContent = snap.pxe_active ? 'PXE: Đang chạy' : 'PXE: Tắt (-no-pxe)';

    els.slotsCounter.textContent = `${snap.active_slots || 0} / ${snap.max_slots || 0}`;
  }

  function renderConfig(snap) {
    const images = snap.images || [];
    const currentSelected = state.configDirty ? els.cfgImage.value : (snap.config.image_name || '');

    els.cfgImage.innerHTML = '';
    if (images.length === 0) {
      const opt = document.createElement('option');
      opt.value = '';
      opt.textContent = '-- Chưa tìm thấy file ảnh trong images/ --';
      els.cfgImage.appendChild(opt);
    } else {
      for (const img of images) {
        const opt = document.createElement('option');
        opt.value = img.name;
        const warnTag = img.engine_ready ? '' : ' [THIẾU PLUGIN]';
        opt.textContent = `${img.name} (${formatBytes(img.size_bytes)} • ${img.engine})${warnTag}`;
        els.cfgImage.appendChild(opt);
      }
      if (currentSelected && images.some((i) => i.name === currentSelected)) {
        els.cfgImage.value = currentSelected;
      } else {
        els.cfgImage.value = images[0].name;
      }
    }

    if (!state.configDirty) {
      const c = snap.config;
      els.cfgLayout.value = c.layout_mode || 'split_cd';
      els.cfgCSize.value = c.c_size_gb || 100;
      els.cfgConcurrency.value = c.max_concurrency || 4;
      els.cfgPostAction.value = c.post_action || 'reboot';
      els.cfgScaleDown.checked = Boolean(c.allow_scale_down);
      els.cfgSyncRTC.checked = Boolean(c.sync_rtc);
      els.cfgAssignHost.checked = Boolean(c.assign_hostname);
      els.cfgHostPrefix.value = c.hostname_prefix || 'PC-';
      els.cfgHostStart.value = c.hostname_start_num || 1;
      els.cfgAutoApprove.checked = Boolean(c.auto_approve);
    }

    const isProxy = snap.dhcp_mode !== 'standalone';
    if (isProxy) {
      els.cfgAutoApprove.checked = false;
      els.cfgAutoApprove.disabled = true;
      els.safetyBox.classList.add('locked');
      els.autoApproveHint.textContent =
        'Đã khóa ở chế độ ProxyDHCP: bắt buộc duyệt thủ công để tránh bung nhầm máy khác trong mạng LAN trường học.';
    } else {
      els.cfgAutoApprove.disabled = false;
      els.safetyBox.classList.remove('locked');
      els.autoApproveHint.textContent =
        'Đang ở chế độ Standalone DHCP cô lập: có thể bật Auto-Approve nếu muốn máy tự động vào hàng đợi.';
    }

    renderPostInstallConfig(snap);
    syncLayoutInputs();
    syncHostnameInputs();
    syncPostInstallInputs();
    updateImageWarning();

    // Render plugins
    els.pluginList.innerHTML = '';
    for (const p of snap.plugins || []) {
      const li = document.createElement('li');
      li.className = 'plugin-item';
      li.title = p.notes || '';
      li.innerHTML = `
        <span>${escapeHTML(p.display_name)}</span>
        <span class="${p.available ? 'plugin-ok' : 'plugin-miss'}">${p.available ? 'Sẵn sàng' : 'Thiếu file'}</span>
      `;
      els.pluginList.appendChild(li);
    }

    // Render WinPE ISOs
    const isos = snap.winpe_isos || [];
    if (isos.length === 0) {
      els.winpeList.innerHTML = '<span class="muted">Chưa có file .iso cứu hộ</span>';
    } else {
      els.winpeList.innerHTML = isos
        .map((iso) => `<span class="chip">${escapeHTML(iso)}</span>`)
        .join('');
    }
  }

  function renderClients(snap) {
    const clients = snap.clients || [];

    // Emit local event logs for state transitions
    for (const c of clients) {
      const prev = state.prevClientStates[c.id];
      if (!prev) {
        logEvent(`Máy mới kết nối: ${c.registration.mac || c.id} (${c.registration.ip || '?'}) — ${c.registration.model || 'Unknown'}`, 'info');
      } else if (prev !== c.state) {
        const label = STATE_LABELS[c.state] || c.state;
        const lvl = c.state === 'completed' ? 'ok' : c.state === 'failed' ? 'err' : 'info';
        logEvent(`Máy ${c.assigned_hostname || c.registration.mac || c.id}: ${STATE_LABELS[prev] || prev} → ${label}`, lvl);
      }
      state.prevClientStates[c.id] = c.state;
    }

    let pending = 0, queued = 0, active = 0, postInstall = 0, completed = 0;
    for (const c of clients) {
      if (c.state === 'pending_approval') pending++;
      else if (c.state === 'queued') queued++;
      else if (c.state === 'deploying' || c.state === 'post_deploy') active++;
      else if (c.state === 'post_install') postInstall++;
      else if (c.state === 'completed') completed++;
    }

    els.clientStats.innerHTML = `
      <div class="kpi-cell"><span class="kpi-label">Tổng</span><strong class="kpi-value tabular-nums">${clients.length}</strong></div>
      <div class="kpi-cell"><span class="kpi-label">Chờ duyệt</span><strong class="kpi-value tabular-nums">${pending}</strong></div>
      <div class="kpi-cell"><span class="kpi-label">Hàng đợi</span><strong class="kpi-value tabular-nums">${queued}</strong></div>
      <div class="kpi-cell"><span class="kpi-label">Đang bung</span><strong class="kpi-value tabular-nums">${active}</strong></div>
      <div class="kpi-cell"><span class="kpi-label">Cài driver</span><strong class="kpi-value tabular-nums">${postInstall}</strong></div>
      <div class="kpi-cell"><span class="kpi-label">Hoàn tất</span><strong class="kpi-value tabular-nums">${completed}</strong></div>
    `;
    if (els.navClientsCount) {
      els.navClientsCount.textContent = String(clients.length);
    }
    els.btnApproveAll.disabled = pending === 0;

    if (clients.length === 0) {
      els.clientsTbody.innerHTML = `
        <tr class="empty-row">
          <td colspan="6">
            Chưa có máy trạm nào kết nối PXE. Hãy khởi động máy phòng thực hành và bấm <strong>F12 / Network Boot</strong>.
          </td>
        </tr>
      `;
      return;
    }

    const activeElement = document.activeElement;
    const focusedClientId = activeElement && activeElement.dataset ? activeElement.dataset.clientId : null;
    const focusedField = activeElement && activeElement.dataset ? activeElement.dataset.field : null;

    const rowsHTML = clients.map((c) => {
      const reg = c.registration || {};
      const internalDisks = (reg.disks || []).filter(
        (d) => !d.removable && String(d.transport || '').toLowerCase() !== 'usb'
      );
      const editable = c.state === 'pending_approval' || c.state === 'failed' || c.state === 'rejected';
      const selectedDisk = state.draftDisks[c.id] ?? c.target_disk ?? (internalDisks[0] ? internalDisks[0].path : '');
      const hostnameVal = state.draftHosts[c.id] ?? c.assigned_hostname ?? '';

      const fwIsUEFI = reg.firmware === 'uefi';
      const fwBadge = fwIsUEFI
        ? '<span class="badge badge-uefi">UEFI</span>'
        : '<span class="badge badge-legacy">LEGACY</span>';
      const sbBadge = fwIsUEFI && reg.secure_boot
        ? '<div><span class="badge badge-sb">Secure Boot</span></div>'
        : '';

      let diskHTML = '';
      if (internalDisks.length === 0) {
        diskHTML = '<span class="error-text">Không có ổ cứng gắn trong</span>';
      } else {
        const opts = internalDisks
          .map((d) => {
            const sel = d.path === selectedDisk ? 'selected' : '';
            const label = `${d.path} — ${d.model || d.transport || 'Disk'} (${formatBytes(d.size_bytes)})`;
            return `<option value="${escapeHTML(d.path)}" ${sel}>${escapeHTML(label)}</option>`;
          })
          .join('');
        diskHTML = `<select class="disk-select" data-client-id="${escapeHTML(c.id)}" data-field="disk" ${editable ? '' : 'disabled'}>${opts}</select>`;
      }

      const warnHTML = (c.warnings && c.warnings.length > 0)
        ? `<ul class="warning-list">${c.warnings.map((w) => `<li class="warning-item">⚠ ${escapeHTML(w)}</li>`).join('')}</ul>`
        : '';

      const queueTag = c.state === 'queued' && c.queue_position > 0 ? ` (#${c.queue_position})` : '';
      const stateLabel = `${STATE_LABELS[c.state] || c.state}${queueTag}`;
      const pct = Math.max(0, Math.min(100, Number(c.progress_percent || 0)));
      const speedText = c.speed_mbps > 0 ? `${c.speed_mbps.toFixed(1)} MB/s` : '';
      const barClass = c.state === 'completed' ? 'done' : c.state === 'failed' ? 'fail' : '';

      const actionButtons = [];
      if (editable) {
        const noDisk = internalDisks.length === 0;
        actionButtons.push(
          `<button class="btn btn-success btn-sm" data-action="approve" data-client-id="${escapeHTML(c.id)}" ${noDisk ? 'disabled' : ''}>Duyệt</button>`
        );
      }
      if (c.state === 'pending_approval') {
        actionButtons.push(
          `<button class="btn btn-ghost btn-sm" data-action="reject" data-client-id="${escapeHTML(c.id)}">Từ chối</button>`
        );
      }
      if (c.state === 'queued' || c.state === 'deploying' || c.state === 'post_deploy' || c.state === 'post_install') {
        actionButtons.push(
          `<button class="btn btn-danger btn-sm" data-action="cancel" data-client-id="${escapeHTML(c.id)}">Hủy</button>`
        );
      }

      return `
        <tr>
          <td>
            <div class="client-mac">${escapeHTML(reg.mac || c.id)}</div>
            <div class="client-meta mono">${escapeHTML(reg.ip || '--')}</div>
            <div class="client-meta">${escapeHTML(reg.model || 'Unknown Model')} • ${formatRAM(reg.ram_bytes)}</div>
          </td>
          <td>
            ${fwBadge}
            ${sbBadge}
          </td>
          <td>
            ${diskHTML}
            ${warnHTML}
          </td>
          <td>
            <input type="text" class="host-input" data-client-id="${escapeHTML(c.id)}" data-field="host"
              value="${escapeHTML(hostnameVal)}" placeholder="Tự động" maxlength="15" ${editable ? '' : 'disabled'}>
          </td>
          <td>
            <div class="progress-wrap">
              <div class="progress-header">
                <span class="badge state-${escapeHTML(c.state)}">${escapeHTML(stateLabel)}</span>
                <span class="mono">${pct.toFixed(0)}%</span>
              </div>
              <div class="progress-bar-bg">
                <div class="progress-bar-fill ${barClass}" style="width: ${pct}%"></div>
              </div>
              <div class="progress-meta">
                <span>${escapeHTML(c.current_step || '')}</span>
                <span class="mono">${escapeHTML(speedText)}</span>
              </div>
              ${c.error_message ? `<div class="error-text">${escapeHTML(c.error_message)}</div>` : ''}
            </div>
          </td>
          <td>
            <div class="action-btns">${actionButtons.join('') || '<span class="muted">--</span>'}</div>
          </td>
        </tr>
      `;
    });

    els.clientsTbody.innerHTML = rowsHTML.join('');

    if (focusedClientId && focusedField) {
      const target = els.clientsTbody.querySelector(
        `[data-client-id="${CSS.escape(focusedClientId)}"][data-field="${CSS.escape(focusedField)}"]`
      );
      if (target && !target.disabled) {
        target.focus();
      }
    }
  }

  function applySnapshot(snap) {
    state.snapshot = snap;
    renderTopBar(snap);
    renderConfig(snap);
    renderClients(snap);
  }

  async function apiRequest(url, options = {}) {
    const res = await fetch(url, {
      headers: { 'Content-Type': 'application/json' },
      ...options,
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) {
      throw new Error(data.error || `HTTP ${res.status}`);
    }
    return data;
  }

  async function saveConfig(ev) {
    ev.preventDefault();
    els.configFeedback.textContent = 'Đang lưu...';
    els.configFeedback.className = 'feedback-text';

    const images = (state.snapshot && state.snapshot.images) || [];
    const selectedImage = images.find((i) => i.name === els.cfgImage.value);

    const payload = {
      image_name: els.cfgImage.value,
      engine: selectedImage ? selectedImage.engine : (state.snapshot?.config?.engine || 'terabyte'),
      layout_mode: els.cfgLayout.value,
      c_size_gb: parseInt(els.cfgCSize.value, 10) || 100,
      allow_scale_down: els.cfgScaleDown.checked,
      max_concurrency: parseInt(els.cfgConcurrency.value, 10) || 4,
      auto_approve: els.cfgAutoApprove.disabled ? false : els.cfgAutoApprove.checked,
      sync_rtc: els.cfgSyncRTC.checked,
      assign_hostname: els.cfgAssignHost.checked,
      hostname_prefix: els.cfgHostPrefix.value.trim() || 'PC-',
      hostname_start_num: parseInt(els.cfgHostStart.value, 10) || 1,
      post_action: els.cfgPostAction.value,
      tbi_image_part_id: state.snapshot?.config?.tbi_image_part_id || '0x1',
      smb_share_url: state.snapshot?.config?.smb_share_url || '',
      post_install: {
        enabled: els.cfgPiEnabled.checked,
        hook: els.cfgPiHook.value || 'runonce',
        nic_driver_pack: els.cfgPiNIC.value || '',
        driver_pack: els.cfgPiDriverPack.value || '',
        driver_tool: els.cfgPiTool.value || '',
        scripts: getSelectedPostInstallScripts(),
        reboot_after: els.cfgPiReboot.checked,
        keep_staged_files: els.cfgPiKeep.checked,
      },
    };

    try {
      await apiRequest('/api/config', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      setConfigDirty(false);
      els.configFeedback.textContent = 'Đã lưu cấu hình!';
      logEvent(`Đã cập nhật cấu hình: ảnh=${payload.image_name || '(chưa chọn)'}, đồng thời=${payload.max_concurrency}, layout=${payload.layout_mode}`, 'ok');
    } catch (err) {
      els.configFeedback.textContent = err.message;
      els.configFeedback.className = 'feedback-text error';
      logEvent(`Lỗi lưu cấu hình: ${err.message}`, 'err');
    }
  }

  async function handleClientAction(clientId, action) {
    try {
      if (action === 'approve') {
        const body = {
          target_disk: state.draftDisks[clientId] || '',
          hostname: state.draftHosts[clientId] || '',
        };
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/approve`, {
          method: 'POST',
          body: JSON.stringify(body),
        });
        delete state.draftDisks[clientId];
        delete state.draftHosts[clientId];
        logEvent(`Đã duyệt máy ${clientId} vào hàng đợi.`, 'ok');
      } else if (action === 'reject') {
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/reject`, { method: 'POST' });
        logEvent(`Đã từ chối máy ${clientId}.`, 'warn');
      } else if (action === 'cancel') {
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/cancel`, { method: 'POST' });
        logEvent(`Đã hủy tác vụ bung ảnh máy ${clientId}.`, 'warn');
      }
    } catch (err) {
      logEvent(`Lỗi thao tác máy ${clientId}: ${err.message}`, 'err');
    }
  }

  function connectSSE() {
    if (state.eventSource) {
      state.eventSource.close();
    }

    const es = new EventSource('/api/events');
    state.eventSource = es;

    es.onopen = () => {
      els.sseDot.className = 'status-dot dot-on';
      els.sseStatus.textContent = 'Trực tuyến (SSE)';
    };

    es.onmessage = (ev) => {
      try {
        const snap = JSON.parse(ev.data);
        applySnapshot(snap);
      } catch (_) {
        // Ignore malformed frame
      }
    };

    es.onerror = () => {
      els.sseDot.className = 'status-dot dot-warn';
      els.sseStatus.textContent = 'Đang kết nối lại...';
    };
  }

  const NAV_META = {
    all: {
      title: 'Tổng quan triển khai',
      desc: 'Bung ảnh hàng loạt phòng thực hành • Offline LAN',
    },
    clients: {
      title: 'Máy trạm PXE',
      desc: 'Danh sách máy trạm chờ duyệt, hàng đợi và tiến độ bung ảnh',
    },
    config: {
      title: 'Cấu hình bung ảnh',
      desc: 'Chọn file ảnh OS, phân vùng đĩa và quy tắc đặt tên máy',
    },
    plugins: {
      title: 'Engine & WinPE',
      desc: 'Kiểm tra công cụ bung ảnh và ISO cứu hộ',
    },
    logs: {
      title: 'Nhật ký hoạt động',
      desc: 'Theo dõi sự kiện kết nối và trạng thái triển khai',
    },
  };

  function applyTheme(theme) {
    const isDark = theme !== 'light';
    document.documentElement.classList.toggle('dark', isDark);
    if (els.themeIconSun) els.themeIconSun.classList.toggle('hidden', !isDark);
    if (els.themeIconMoon) els.themeIconMoon.classList.toggle('hidden', isDark);
    if (els.themeLabel) els.themeLabel.textContent = isDark ? 'Giao diện: Tối' : 'Giao diện: Sáng';
    try {
      window.localStorage.setItem('lan-deploy-theme', isDark ? 'dark' : 'light');
    } catch (_) {}
  }

  function setMobileNav(open) {
    if (!els.studioShell || !els.mobileBackdrop) return;
    els.studioShell.classList.toggle('mobile-nav-open', open);
    els.mobileBackdrop.classList.toggle('hidden', !open);
  }

  function selectNavTab(tab) {
    const meta = NAV_META[tab] || NAV_META.all;
    if (els.headerViewTitle) els.headerViewTitle.textContent = meta.title;
    if (els.headerViewDesc) els.headerViewDesc.textContent = meta.desc;

    for (const btn of els.navItems) {
      btn.classList.toggle('active', btn.dataset.nav === tab);
    }

    const showAll = tab === 'all';
    if (els.secClients) els.secClients.classList.toggle('hidden', !showAll && tab !== 'clients');
    if (els.secConfig) els.secConfig.classList.toggle('hidden', !showAll && tab !== 'config');
    if (els.secPlugins) els.secPlugins.classList.toggle('hidden', !showAll && tab !== 'plugins');
    if (els.secLogs) els.secLogs.classList.toggle('hidden', !showAll && tab !== 'logs');
    if (els.workspaceGrid) {
      els.workspaceGrid.classList.toggle('hidden', !showAll && tab !== 'config' && tab !== 'plugins');
      els.workspaceGrid.style.gridTemplateColumns = showAll ? '' : '1fr';
    }
    setMobileNav(false);
  }

  function initStudioShell() {
    let savedTheme = 'dark';
    try {
      savedTheme = window.localStorage.getItem('lan-deploy-theme') || 'dark';
    } catch (_) {}
    applyTheme(savedTheme);

    try {
      if (window.localStorage.getItem('lan-deploy-sidebar-collapsed') === 'true' && els.studioShell) {
        els.studioShell.classList.add('sidebar-collapsed');
      }
    } catch (_) {}

    if (els.btnThemeToggle) {
      els.btnThemeToggle.addEventListener('click', () => {
        const currentlyDark = document.documentElement.classList.contains('dark');
        applyTheme(currentlyDark ? 'light' : 'dark');
      });
    }

    if (els.btnSidebarCollapse && els.studioShell) {
      els.btnSidebarCollapse.addEventListener('click', () => {
        const collapsed = els.studioShell.classList.toggle('sidebar-collapsed');
        try {
          window.localStorage.setItem('lan-deploy-sidebar-collapsed', collapsed ? 'true' : 'false');
        } catch (_) {}
      });
    }

    if (els.btnMobileNav) {
      els.btnMobileNav.addEventListener('click', () => setMobileNav(true));
    }
    if (els.mobileBackdrop) {
      els.mobileBackdrop.addEventListener('click', () => setMobileNav(false));
    }

    for (const btn of els.navItems) {
      btn.addEventListener('click', () => selectNavTab(btn.dataset.nav));
    }
  }

  async function bootstrap() {
    initStudioShell();
    els.configForm.addEventListener('submit', saveConfig);
    els.configForm.addEventListener('input', () => {
      setConfigDirty(true);
      els.configFeedback.textContent = '';
    });
    els.configForm.addEventListener('change', () => {
      setConfigDirty(true);
      syncLayoutInputs();
      syncHostnameInputs();
      syncPostInstallInputs();
      updateImageWarning();
    });

    els.btnApproveAll.addEventListener('click', async () => {
      try {
        const res = await apiRequest('/api/clients/approve-all', { method: 'POST' });
        logEvent(`Đã duyệt hàng loạt ${res.approved || 0} máy trạm vào hàng đợi.`, 'ok');
      } catch (err) {
        logEvent(`Lỗi duyệt hàng loạt: ${err.message}`, 'err');
      }
    });

    els.clientsTbody.addEventListener('change', (ev) => {
      const target = ev.target;
      const clientId = target.dataset.clientId;
      if (!clientId) return;
      if (target.dataset.field === 'disk') {
        state.draftDisks[clientId] = target.value;
      }
    });

    els.clientsTbody.addEventListener('input', (ev) => {
      const target = ev.target;
      const clientId = target.dataset.clientId;
      if (!clientId) return;
      if (target.dataset.field === 'host') {
        state.draftHosts[clientId] = target.value;
      }
    });

    els.clientsTbody.addEventListener('click', (ev) => {
      const btn = ev.target.closest('button[data-action]');
      if (!btn) return;
      handleClientAction(btn.dataset.clientId, btn.dataset.action);
    });

    els.btnClearLog.addEventListener('click', () => {
      els.eventLog.innerHTML = '';
    });

    try {
      const snap = await apiRequest('/api/snapshot');
      applySnapshot(snap);
      logEvent('Đã kết nối máy chủ LAN Deploy.', 'ok');
    } catch (err) {
      logEvent(`Không thể tải trạng thái ban đầu: ${err.message}`, 'err');
    }

    connectSSE();
  }

  bootstrap();
})();
