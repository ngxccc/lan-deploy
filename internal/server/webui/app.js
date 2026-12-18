(() => {
  'use strict';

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

  const NAV_TITLES = {
    all: 'Tổng quan triển khai',
    clients: 'Máy trạm PXE',
    config: 'Cấu hình bung ảnh',
    plugins: 'Engine & WinPE',
    logs: 'Nhật ký hoạt động',
    console: 'Console Server',
  };

  const CONFIG_SUBTABS = ['general', 'network', 'postinstall', 'utilities'];

  const EMPTY_MESSAGES = {
    clientsHTML: 'Chưa có máy trạm nào kết nối PXE. Khởi động máy phòng thực hành và bấm <strong>F12 / Network Boot</strong>.',
    imagesOption: '-- Chưa tìm thấy file ảnh trong images/ --',
    scriptsText: 'Chưa có file .msi, .ps1, .cmd hoặc .bat trong postinstall/scripts/',
    builtinTasksText: 'Không có tác vụ tích hợp nào.',
    wingetPresetsText: 'Không có gói winget gợi ý nào.',
    onlineInstallersText: 'Chưa có link cài đặt trực tiếp. Không cần Windows Update hay Microsoft Store/winget.',
    modelRulesText: 'Chưa có quy tắc theo model; tất cả máy sẽ dùng gói driver mặc định ở trên.',
    winpeText: 'Chưa có file .iso cứu hộ',
  };

  const MAX_DRIVER_MODEL_RULES = 64;
  const MAX_MODEL_PATTERN_BYTES = 128;
  const MAX_WINGET_PACKAGES = 32;
  const MAX_ONLINE_INSTALLERS = 16;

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

  function buildImageWarning(images, selectedName) {
    const list = Array.isArray(images) ? images : [];
    const img = list.find((i) => i.name === selectedName);
    if (!img) {
      if (list.length === 0) {
        return 'Thư mục images/ chưa có file ảnh (.tbi, .wim, .esd, .img.zst). Hãy chép file ảnh vào images/.';
      }
      return '';
    }
    if (img.engine_ready) {
      return '';
    }
    switch (img.engine) {
      case 'terabyte':
        return `Cảnh báo: Engine "terabyte" chưa sẵn sàng! Hãy chép binary plugins/terabyte/imagel để bung file ${img.name}.`;
      case 'partclone':
        return `Cảnh báo: Engine "partclone" chưa sẵn sàng cho file ${img.name}. Hãy kiểm tra gói partclone trong initramfs.`;
      case 'wimlib':
        return `Cảnh báo: Engine "wimlib" chưa sẵn sàng cho file ${img.name}. Hãy kiểm tra gói wimlib-imagex trong initramfs.`;
      default:
        return `Cảnh báo: Engine "${img.engine}" chưa sẵn sàng để bung file ${img.name}.`;
    }
  }

  function computeClientStats(clients, maxSlots) {
    const list = Array.isArray(clients) ? clients : [];
    let pending = 0;
    let queued = 0;
    let active = 0;
    let postInstall = 0;
    let completed = 0;

    for (const c of list) {
      if (c.state === 'pending_approval') pending++;
      else if (c.state === 'queued') queued++;
      else if (c.state === 'deploying' || c.state === 'post_deploy') active++;
      else if (c.state === 'post_install') postInstall++;
      else if (c.state === 'completed') completed++;
    }

    const slots = Number.isFinite(Number(maxSlots)) && Number(maxSlots) > 0 ? Number(maxSlots) : 0;
    return {
      total: list.length,
      pending,
      queued,
      active,
      postInstall,
      completed,
      activeDisplay: `${active} / ${slots}`,
    };
  }

  function resolveVisibleSections(activeTab) {
    const tab = NAV_TITLES[activeTab] ? activeTab : 'all';
    return {
      overviewSummary: tab === 'all',
      clients: tab === 'all' || tab === 'clients',
      config: tab === 'config',
      plugins: tab === 'plugins',
      logs: tab === 'all' || tab === 'logs',
      console: tab === 'console',
    };
  }

  function appendConsoleEntry(entries, entry, maxEntries = 500) {
    const list = Array.isArray(entries) ? entries.slice() : [];
    if (!entry || typeof entry !== 'object') {
      return list;
    }
    const seq = Number(entry.seq) || 0;
    if (seq > 0 && list.some((item) => Number(item.seq) === seq)) {
      return list;
    }
    list.push({
      seq,
      timestamp: String(entry.timestamp || ''),
      level: String(entry.level || 'info'),
      message: String(entry.message || ''),
    });
    const cap = Number.isFinite(Number(maxEntries)) && Number(maxEntries) > 0 ? Number(maxEntries) : 500;
    if (list.length > cap) {
      return list.slice(list.length - cap);
    }
    return list;
  }

  function filterConsoleEntries(entries, query) {
    const list = Array.isArray(entries) ? entries : [];
    const q = String(query || '').trim().toLowerCase();
    if (!q) {
      return list;
    }
    return list.filter((entry) => {
      const msg = String((entry && entry.message) || '').toLowerCase();
      const ts = String((entry && entry.timestamp) || '').toLowerCase();
      const lvl = String((entry && entry.level) || '').toLowerCase();
      return msg.includes(q) || ts.includes(q) || lvl.includes(q);
    });
  }

  function formatConsoleEntriesText(entries) {
    const list = Array.isArray(entries) ? entries : [];
    return list.map((entry) => {
      const ts = String((entry && entry.timestamp) || '').trim();
      const msg = String((entry && entry.message) || '');
      return ts ? `[${ts}] ${msg}` : msg;
    }).join('\n');
  }

  function resolveConfigSubtab(tab) {
    return CONFIG_SUBTABS.includes(tab) ? tab : 'general';
  }

  function shouldShowConfigNavDot(dirty, activeTab) {
    return Boolean(dirty && activeTab !== 'config');
  }

  function summarizeActiveConfig(snapshot) {
    const snap = snapshot || {};
    const cfg = snap.config || {};
    const images = Array.isArray(snap.images) ? snap.images : [];
    const imgName = String(cfg.image_name || '').trim();
    const matchedImg = images.find((i) => i.name === imgName);

    let imageValue = imgName || 'Chưa chọn ảnh OS';
    let imageMeta = 'Chép file .tbi/.wim/.esd/.img.zst vào images/';
    let imageTone = imgName ? 'neutral' : 'warn';
    if (matchedImg) {
      imageMeta = `${formatBytes(matchedImg.size_bytes)} • ${matchedImg.engine}${matchedImg.engine_ready ? '' : ' • Thiếu plugin'}`;
      imageTone = matchedImg.engine_ready ? 'ok' : 'danger';
    } else if (imgName) {
      imageMeta = `${cfg.engine || 'unknown'} • Không thấy trong images/`;
      imageTone = 'warn';
    }

    const layoutText = cfg.layout_mode === 'full_c'
      ? 'Gộp Full C:'
      : `Chia C: ${cfg.c_size_gb || 100} GB + D:`;
    const postActionMap = { reboot: 'Reboot', shutdown: 'Shutdown', idle: 'Idle' };
    const postActionText = postActionMap[cfg.post_action] || 'Reboot';
    const concurrency = Number(cfg.max_concurrency) || 4;
    const hostText = cfg.assign_hostname
      ? `${cfg.hostname_prefix || 'PC-'}${cfg.hostname_start_num || 1}+`
      : 'Giữ tên cũ';

    let transferValue = 'HTTP (LAN)';
    let transferMeta = `Tối đa ${concurrency} máy song song`;
    let transferTone = 'neutral';
    if (cfg.multicast_enabled) {
      const mcReady = Boolean(snap.multicast && snap.multicast.available);
      transferValue = 'Multicast (udpcast)';
      transferMeta = mcReady
        ? `Tối thiểu ${cfg.multicast_min_clients || 2} máy • UDP ${cfg.multicast_port_base || 9000}`
        : 'Thiếu binary udp-sender trên server';
      transferTone = mcReady ? 'ok' : 'warn';
    } else if (String(cfg.smb_share_url || '').trim()) {
      transferValue = 'SMB trực tiếp';
      transferMeta = String(cfg.smb_share_url).trim();
      transferTone = 'ok';
    }

    const pi = cfg.post_install || {};
    let postInstallValue = 'Đang tắt';
    let postInstallMeta = 'Chỉ bung ảnh hệ điều hành';
    let postInstallTone = 'neutral';
    if (pi.enabled) {
      const parts = [];
      if (pi.online_drivers) parts.push('Driver online');
      if (pi.driver_pack) parts.push('Gói driver');
      if (Array.isArray(pi.driver_model_rules) && pi.driver_model_rules.length > 0) {
        parts.push(`${pi.driver_model_rules.length} quy tắc model`);
      }
      if (pi.driver_tool) parts.push(pi.driver_tool);
      const wgCount = Array.isArray(pi.winget_packages) ? pi.winget_packages.length : 0;
      if (wgCount > 0) parts.push(`${wgCount} Winget`);
      const instCount = Array.isArray(pi.online_installers) ? pi.online_installers.length : 0;
      if (instCount > 0) parts.push(`${instCount} HTTPS`);
      const taskCount = Array.isArray(pi.builtin_tasks) ? pi.builtin_tasks.length : 0;
      if (taskCount > 0) parts.push(`${taskCount} tiện ích`);
      const scriptCount = Array.isArray(pi.scripts) ? pi.scripts.length : 0;
      if (scriptCount > 0) parts.push(`${scriptCount} script`);

      const runnerReady = !snap.windows_runner || Boolean(snap.windows_runner.available);
      postInstallValue = runnerReady ? 'Đang bật' : 'Bật (thiếu runner)';
      postInstallMeta = parts.length > 0 ? parts.join(' • ') : 'Chưa chọn mục nào';
      postInstallTone = runnerReady ? 'ok' : 'warn';
    }

    return {
      image: { value: imageValue, meta: imageMeta, tone: imageTone },
      deploy: { value: layoutText, meta: `${concurrency} máy • ${postActionText} • ${hostText}`, tone: 'neutral' },
      transfer: { value: transferValue, meta: transferMeta, tone: transferTone },
      postInstall: { value: postInstallValue, meta: postInstallMeta, tone: postInstallTone },
    };
  }

  function getThemeState(theme) {
    const isDark = theme !== 'light';
    return {
      isDark,
      hideSun: isDark,
      hideMoon: !isDark,
      label: isDark ? 'Giao diện: Tối' : 'Giao diện: Sáng',
    };
  }

  function byteLengthUTF8(str) {
    if (typeof TextEncoder !== 'undefined') {
      return new TextEncoder().encode(str).length;
    }
    return Buffer.byteLength(str, 'utf8');
  }

  function normalizeModelDriverRules(rawRules) {
    const input = Array.isArray(rawRules) ? rawRules : [];
    const rules = [];
    const seen = new Set();

    for (let i = 0; i < input.length; i++) {
      const row = input[i] || {};
      const pattern = String(row.model_pattern ?? '').trim();
      const pack = String(row.driver_pack ?? '').trim();
      if (!pattern && !pack) {
        continue;
      }
      if (!pattern || !pack) {
        return {
          rules: [],
          error: `Quy tắc model #${i + 1} cần điền đủ cả tên model và gói driver.`,
        };
      }
      if (/[\x00-\x1f\x7f]/.test(pattern)) {
        return {
          rules: [],
          error: `Mẫu model "${pattern}" chứa ký tự điều khiển không hợp lệ.`,
        };
      }
      if (byteLengthUTF8(pattern) > MAX_MODEL_PATTERN_BYTES) {
        return {
          rules: [],
          error: `Mẫu model "${pattern}" vượt quá ${MAX_MODEL_PATTERN_BYTES} byte.`,
        };
      }
      const key = pattern.toLowerCase();
      if (seen.has(key)) {
        return {
          rules: [],
          error: `Trùng mẫu model "${pattern}" (không phân biệt chữ hoa/thường).`,
        };
      }
      seen.add(key);
      rules.push({ model_pattern: pattern, driver_pack: pack });
      if (rules.length > MAX_DRIVER_MODEL_RULES) {
        return {
          rules: [],
          error: `Chỉ hỗ trợ tối đa ${MAX_DRIVER_MODEL_RULES} quy tắc ánh xạ model.`,
        };
      }
    }

    return { rules, error: '' };
  }

  function parseWingetPackages(presetIDs, customRaw) {
    const rawList = [];
    if (Array.isArray(presetIDs)) {
      for (const id of presetIDs) {
        const t = String(id || '').trim();
        if (t) rawList.push(t);
      }
    }
    if (typeof customRaw === 'string' && customRaw.trim() !== '') {
      for (const part of customRaw.split(/[,;\r\n]+/)) {
        const t = part.trim();
        if (t) rawList.push(t);
      }
    }

    const packages = [];
    const seen = new Set();
    for (const id of rawList) {
      if (id.length > 128) {
        return { packages: [], error: `Mã winget "${id}" vượt quá 128 ký tự.` };
      }
      if (id.startsWith('-') || id.startsWith('.') || id.endsWith('.') || id.includes('..') || !id.includes('.')) {
        return { packages: [], error: `Mã winget "${id}" phải có định dạng Publisher.Package (VD: Google.Chrome).` };
      }
      if (!/^[A-Za-z0-9._+-]+$/.test(id)) {
        return { packages: [], error: `Mã winget "${id}" chứa ký tự không hợp lệ.` };
      }
      const key = id.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      packages.push(id);
      if (packages.length > MAX_WINGET_PACKAGES) {
        return { packages: [], error: `Chỉ hỗ trợ tối đa ${MAX_WINGET_PACKAGES} gói winget.` };
      }
    }
    return { packages, error: '' };
  }

  function normalizeOnlineInstallers(rawItems) {
    const input = Array.isArray(rawItems) ? rawItems : [];
    const installers = [];
    const seen = new Set();

    for (let i = 0; i < input.length; i++) {
      const row = input[i] || {};
      const name = String(row.name ?? '').trim();
      const url = String(row.url ?? '').trim();
      const silentArgs = String(row.silent_args ?? '').trim();
      const sha256 = String(row.sha256 ?? '').trim().toLowerCase();
      if (!name && !url && !silentArgs && !sha256) {
        continue;
      }
      if (!name || !url) {
        return { installers: [], error: `Link tải trực tiếp #${i + 1} cần điền đủ Tên và URL.` };
      }
      if (!/^https?:\/\/\S+$/i.test(url)) {
        return { installers: [], error: `Link tải "${name}" phải bắt đầu bằng http:// hoặc https://.` };
      }
      if (sha256 && !/^[0-9a-f]{64}$/.test(sha256)) {
        return { installers: [], error: `SHA-256 của "${name}" phải gồm đúng 64 ký tự hex (hoặc để trống).` };
      }
      const key = name.toLowerCase();
      if (seen.has(key)) {
        return { installers: [], error: `Trùng tên link tải trực tiếp "${name}".` };
      }
      seen.add(key);
      const entry = { name, url };
      if (silentArgs) entry.silent_args = silentArgs;
      if (sha256) entry.sha256 = sha256;
      installers.push(entry);
      if (installers.length > MAX_ONLINE_INSTALLERS) {
        return { installers: [], error: `Chỉ hỗ trợ tối đa ${MAX_ONLINE_INSTALLERS} link tải trực tiếp.` };
      }
    }
    return { installers, error: '' };
  }

  function groupBuiltinTasks(tasks) {
    const list = Array.isArray(tasks) ? tasks : [];
    const buckets = {
      system: { key: 'system', label: 'Hệ thống, Hiệu năng & Phòng máy', tasks: [] },
      explorer: { key: 'explorer', label: 'File Explorer & Desktop', tasks: [] },
      ui_input: { key: 'ui_input', label: 'Taskbar, Giao diện & Chuột/Phím', tasks: [] },
      privacy: { key: 'privacy', label: 'Quyền riêng tư, Gỡ quảng cáo & Tối ưu', tasks: [] },
    };
    for (const task of list) {
      if (!task || !task.id) continue;
      const cat = String(task.category || '').toLowerCase();
      if (cat === 'explorer') {
        buckets.explorer.tasks.push(task);
      } else if (cat === 'ui_input') {
        buckets.ui_input.tasks.push(task);
      } else if (cat === 'privacy') {
        buckets.privacy.tasks.push(task);
      } else {
        buckets.system.tasks.push(task);
      }
    }
    return [buckets.system, buckets.explorer, buckets.ui_input, buckets.privacy].filter((g) => g.tasks.length > 0);
  }

  function hasPostInstallItems(pi) {
    if (!pi || typeof pi !== 'object') return false;
    if (Boolean(pi.online_drivers)) return true;
    if (String(pi.nic_driver_pack || '').trim() !== '') return true;
    if (String(pi.driver_pack || '').trim() !== '') return true;
    if (String(pi.driver_tool || '').trim() !== '') return true;
    if (Array.isArray(pi.scripts) && pi.scripts.some((s) => String(s || '').trim() !== '')) {
      return true;
    }
    if (Array.isArray(pi.winget_packages) && pi.winget_packages.some((w) => String(w || '').trim() !== '')) {
      return true;
    }
    if (Array.isArray(pi.online_installers) && pi.online_installers.some((o) => (
      o && (String(o.name || '').trim() !== '' || String(o.url || '').trim() !== '')
    ))) {
      return true;
    }
    if (Array.isArray(pi.builtin_tasks) && pi.builtin_tasks.some((t) => String(t || '').trim() !== '')) {
      return true;
    }
    if (Array.isArray(pi.driver_model_rules) && pi.driver_model_rules.some((r) => (
      r && (String(r.model_pattern || '').trim() !== '' || String(r.driver_pack || '').trim() !== '')
    ))) {
      return true;
    }
    return false;
  }

  function formatSaveConfigFeedback({ requestedPostInstall, savedConfig, configPersisted }) {
    const requestedEmptyEnabled = Boolean(
      requestedPostInstall &&
      requestedPostInstall.enabled &&
      !hasPostInstallItems(requestedPostInstall)
    );
    const savedDisabled = Boolean(
      savedConfig &&
      savedConfig.post_install &&
      !savedConfig.post_install.enabled
    );
    if (requestedEmptyEnabled && savedDisabled) {
      return 'Đã lưu cấu hình (tự động tắt Post-Install vì chưa chọn driver, công cụ, tác vụ, script hoặc quy tắc model nào).';
    }
    return configPersisted ? 'Đã lưu cấu hình vào config.json!' : 'Đã lưu cấu hình!';
  }

  function formatWindowsRunnerBadge(runner) {
    const meta = runner || {};
    if (meta.available) {
      const sizePart = meta.size_bytes ? ` (${formatBytes(meta.size_bytes)})` : '';
      return {
        available: true,
        badgeText: `lan-deploy.exe sẵn sàng${sizePart}`,
        badgeClass: 'badge badge-standalone',
        warningText: '',
      };
    }
    return {
      available: false,
      badgeText: 'Thiếu lan-deploy.exe',
      badgeClass: 'badge badge-proxy',
      warningText: 'Chưa tìm thấy binary Windows lan-deploy.exe để chạy Post-Install. Hãy build bằng ./scripts/build-all.sh hoặc chép lan-deploy.exe vào dist/ hoặc thư mục gốc.',
    };
  }

  function resolveAutoFillSMBURL(smbDetection, serverIP) {
    const det = smbDetection || {};
    const detected = String(det.detected_url || '').trim();
    if (detected) {
      return { url: detected, detected: true, shareName: String(det.share_name || '').trim() };
    }
    const suggested = String(det.suggested_url || '').trim();
    if (suggested) {
      return { url: suggested, detected: false, shareName: '' };
    }
    const ip = String(serverIP || '').trim();
    if (ip) {
      return { url: `//${ip}/images`, detected: false, shareName: '' };
    }
    return { url: '', detected: false, shareName: '' };
  }

  function formatMulticastBanner(config, multicast) {
    const cfg = config || {};
    const mc = multicast || {};
    const enabled = Boolean(cfg.multicast_enabled);
    const active = Boolean(mc.active);
    const waiting = Number(mc.waiting_clients || 0);
    const activeClients = Number(mc.active_clients || 0);
    const minClients = Number(cfg.multicast_min_clients || 2);
    const available = Boolean(mc.available);

    if (!enabled && !active) {
      return { visible: false, active: false, text: '', canStart: false, canCancel: false, errorText: '' };
    }
    if (active) {
      const imgLabel = mc.image_name ? ` (${mc.image_name})` : '';
      const portLabel = mc.port_base ? ` • UDP ${mc.port_base}` : '';
      return {
        visible: true,
        active: true,
        text: `Đang phát đợt ${mc.session_id || ''}${imgLabel}${portLabel} — ${activeClients} máy đang nhận${waiting > 0 ? `, ${waiting} máy chờ đợt kế tiếp` : ''}.`,
        canStart: false,
        canCancel: true,
        errorText: String(mc.last_error || ''),
      };
    }
    let text = `Chế độ Multicast đang bật — đã duyệt ${waiting}/${minClients} máy (tự phát khi đủ ${minClients} máy hoặc bấm "Phát Multicast ngay").`;
    if (!available) {
      text = mc.notes || 'Chưa có binary udp-sender trên máy chủ.';
    } else if (mc.last_error) {
      text = `Lỗi Multicast gần nhất: ${mc.last_error}`;
    }
    return {
      visible: true,
      active: false,
      text,
      canStart: available && waiting > 0,
      canCancel: false,
      errorText: String(mc.last_error || ''),
    };
  }

  function buildConfigPayload(formState, snapshot) {
    const snap = snapshot || {};
    const snapCfg = snap.config || {};
    const images = Array.isArray(snap.images) ? snap.images : [];
    const selectedImage = images.find((i) => i.name === formState.image_name);
    const isProxy = snap.dhcp_mode !== 'standalone';
    const normalizedRules = normalizeModelDriverRules(formState.pi_model_rules);
    if (normalizedRules.error) {
      return { payload: null, error: normalizedRules.error, errorTab: 'postinstall' };
    }

    const wingetRes = parseWingetPackages(
      formState.pi_winget_packages !== undefined ? formState.pi_winget_packages : formState.pi_winget_presets,
      formState.pi_winget_custom || ''
    );
    if (wingetRes.error) {
      return { payload: null, error: wingetRes.error, errorTab: 'postinstall' };
    }
    const onlineInstallersRes = normalizeOnlineInstallers(formState.pi_online_installers);
    if (onlineInstallersRes.error) {
      return { payload: null, error: onlineInstallersRes.error, errorTab: 'postinstall' };
    }

    const scripts = Array.isArray(formState.pi_scripts)
      ? formState.pi_scripts.map((s) => String(s || '').trim()).filter(Boolean)
      : [];
    const builtinTasks = Array.isArray(formState.pi_builtin_tasks)
      ? formState.pi_builtin_tasks.map((t) => String(t || '').trim()).filter(Boolean)
      : [];

    const payload = {
      image_name: formState.image_name || '',
      engine: selectedImage ? selectedImage.engine : (snapCfg.engine || 'terabyte'),
      layout_mode: formState.layout_mode || 'split_cd',
      c_size_gb: parseInt(formState.c_size_gb, 10) || 100,
      allow_scale_down: Boolean(formState.allow_scale_down),
      max_concurrency: parseInt(formState.max_concurrency, 10) || 4,
      auto_approve: isProxy ? false : Boolean(formState.auto_approve),
      sync_rtc: Boolean(formState.sync_rtc),
      assign_hostname: Boolean(formState.assign_hostname),
      hostname_prefix: String(formState.hostname_prefix ?? '').trim() || 'PC-',
      hostname_start_num: parseInt(formState.hostname_start_num, 10) || 1,
      post_action: formState.post_action || 'reboot',
      tbi_image_part_id: snapCfg.tbi_image_part_id || '0x1',
      smb_share_url: formState.smb_share_url !== undefined
        ? String(formState.smb_share_url || '').trim()
        : (snapCfg.smb_share_url || ''),
      smb_username: formState.smb_username !== undefined
        ? String(formState.smb_username || '').trim()
        : (snapCfg.smb_username || ''),
      smb_password: formState.smb_password !== undefined
        ? String(formState.smb_password || '')
        : '',
      clear_smb_password: Boolean(formState.clear_smb_password),
      multicast_enabled: formState.multicast_enabled !== undefined
        ? Boolean(formState.multicast_enabled)
        : Boolean(snapCfg.multicast_enabled),
      multicast_min_clients: formState.multicast_min_clients !== undefined
        ? (parseInt(formState.multicast_min_clients, 10) || 2)
        : (snapCfg.multicast_min_clients || 2),
      multicast_wait_sec: formState.multicast_wait_sec !== undefined
        ? (parseInt(formState.multicast_wait_sec, 10) || 30)
        : (snapCfg.multicast_wait_sec || 30),
      multicast_port_base: formState.multicast_port_base !== undefined
        ? (parseInt(formState.multicast_port_base, 10) || 9000)
        : (snapCfg.multicast_port_base || 9000),
      multicast_max_bitrate: formState.multicast_max_bitrate !== undefined
        ? String(formState.multicast_max_bitrate || '').trim()
        : (snapCfg.multicast_max_bitrate || ''),
      post_install: {
        enabled: Boolean(formState.pi_enabled),
        hook: formState.pi_hook || 'runonce',
        nic_driver_pack: formState.pi_nic_driver_pack || '',
        driver_pack: formState.pi_driver_pack || '',
        driver_model_rules: normalizedRules.rules,
        online_drivers: Boolean(formState.pi_online_drivers),
        driver_tool: formState.pi_driver_tool || '',
        scripts,
        winget_packages: wingetRes.packages,
        online_installers: onlineInstallersRes.installers,
        builtin_tasks: builtinTasks,
        reboot_after: Boolean(formState.pi_reboot_after),
        keep_staged_files: Boolean(formState.pi_keep_staged_files),
      },
    };
    return { payload, error: '', errorTab: '' };
  }

  function formatLogModalContent(resp) {
    const data = resp || {};
    const sizeText = formatBytes(data.size_bytes || 0);
    let updatedText = '';
    if (data.updated_at) {
      const d = new Date(data.updated_at);
      if (!Number.isNaN(d.getTime())) {
        updatedText = ` • Cập nhật ${d.toTimeString().slice(0, 8)}`;
      }
    }
    const metaText = `${sizeText}${updatedText}`;
    const noticeText = data.truncated
      ? 'Log vượt quá 64 KB — đang hiển thị phần cuối mới nhất từ máy trạm.'
      : '';
    const bodyText = data.log ? String(data.log) : '(File log trống)';
    return { metaText, noticeText, bodyText };
  }

  function createLogModalController({ fetchLog, onRender }) {
    let seq = 0;
    let openClientId = '';
    let openTitle = '';

    async function load(clientId, displayTitle) {
      const reqSeq = ++seq;
      openClientId = clientId;
      openTitle = displayTitle || clientId;
      onRender({
        open: true,
        title: `Log Post-Install — ${openTitle}`,
        metaText: 'Đang tải...',
        noticeText: '',
        bodyText: 'Đang tải log từ máy chủ...',
        loading: true,
      });

      try {
        const resp = await fetchLog(clientId);
        if (reqSeq !== seq || openClientId !== clientId) {
          return false;
        }
        const formatted = formatLogModalContent(resp);
        onRender({
          open: true,
          title: `Log Post-Install — ${openTitle}`,
          metaText: formatted.metaText,
          noticeText: formatted.noticeText,
          bodyText: formatted.bodyText,
          loading: false,
        });
        return true;
      } catch (err) {
        if (reqSeq !== seq || openClientId !== clientId) {
          return false;
        }
        onRender({
          open: true,
          title: `Log Post-Install — ${openTitle}`,
          metaText: 'Không tải được log',
          noticeText: err && err.message ? err.message : 'Lỗi tải log.',
          bodyText: '',
          loading: false,
        });
        return false;
      }
    }

    function close() {
      seq++;
      openClientId = '';
      openTitle = '';
      onRender({
        open: false,
        title: 'Log Post-Install',
        metaText: '',
        noticeText: '',
        bodyText: '',
        loading: false,
      });
    }

    async function refresh() {
      if (!openClientId) return false;
      return load(openClientId, openTitle);
    }

    return {
      open: load,
      close,
      refresh,
      getActiveClientId: () => openClientId,
    };
  }

  const exportedHelpers = {
    STATE_LABELS,
    NAV_TITLES,
    CONFIG_SUBTABS,
    EMPTY_MESSAGES,
    escapeHTML,
    formatBytes,
    formatRAM,
    buildImageWarning,
    computeClientStats,
    resolveVisibleSections,
    resolveConfigSubtab,
    shouldShowConfigNavDot,
    summarizeActiveConfig,
    getThemeState,
    normalizeModelDriverRules,
    parseWingetPackages,
    normalizeOnlineInstallers,
    groupBuiltinTasks,
    hasPostInstallItems,
    formatSaveConfigFeedback,
    formatWindowsRunnerBadge,
    resolveAutoFillSMBURL,
    formatMulticastBanner,
    buildConfigPayload,
    formatLogModalContent,
    createLogModalController,
    appendConsoleEntry,
    filterConsoleEntries,
    formatConsoleEntriesText,
  };

  if (typeof module !== 'undefined' && module.exports) {
    module.exports = exportedHelpers;
  }

  if (typeof document === 'undefined' || typeof window === 'undefined') {
    return;
  }

  const state = {
    snapshot: null,
    activeTab: 'all',
    activeConfigTab: 'general',
    configDirty: false,
    draftDisks: Object.create(null),
    draftHosts: Object.create(null),
    prevClientStates: Object.create(null),
    lastImagesKey: '',
    lastPostInstallKey: '',
    lastPostInstallCatalogKey: '',
    lastDMIModelsKey: '',
    consoleEntries: [],
    consoleMaxEntries: 500,
    consoleFilter: '',
    consoleAutoScroll: true,
    eventSource: null,
  };

  const els = {
    serverAddr: document.getElementById('server-addr'),
    dhcpBadge: document.getElementById('dhcp-badge'),
    pxeDot: document.getElementById('pxe-dot'),
    pxeStatus: document.getElementById('pxe-status'),
    sseDot: document.getElementById('sse-dot'),
    sseStatus: document.getElementById('sse-status'),

    secOverviewSummary: document.getElementById('overview-config-summary'),
    overviewDirtyBadge: document.getElementById('overview-dirty-badge'),
    btnOverviewEditConfig: document.getElementById('btn-overview-edit-config'),
    overviewJumpCells: Array.from(document.querySelectorAll('[data-jump-config-tab]')),
    ovCfgImage: document.getElementById('ov-cfg-image'),
    ovCfgImageMeta: document.getElementById('ov-cfg-image-meta'),
    ovCfgDeploy: document.getElementById('ov-cfg-deploy'),
    ovCfgDeployMeta: document.getElementById('ov-cfg-deploy-meta'),
    ovCfgTransfer: document.getElementById('ov-cfg-transfer'),
    ovCfgTransferMeta: document.getElementById('ov-cfg-transfer-meta'),
    ovCfgPostInstall: document.getElementById('ov-cfg-postinstall'),
    ovCfgPostInstallMeta: document.getElementById('ov-cfg-postinstall-meta'),

    configForm: document.getElementById('config-form'),
    configDirtyBadge: document.getElementById('config-dirty-badge'),
    configSubtabs: Array.from(document.querySelectorAll('.config-subtab[data-config-tab]')),
    configTabPanels: Array.from(document.querySelectorAll('.config-tabpanel[data-config-panel]')),
    cfgPiTabBadge: document.getElementById('cfg-pi-tab-badge'),
    cfgUtilitiesCount: document.getElementById('cfg-utilities-count'),
    cfgUtilitiesSummary: document.getElementById('cfg-utilities-summary'),
    piUtilitiesEnableBanner: document.getElementById('pi-utilities-enable-banner'),
    btnEnablePiFromUtilities: document.getElementById('btn-enable-pi-from-utilities'),
    piUtilitiesFields: document.getElementById('pi-utilities-fields'),
    btnUtilitiesClearAll: document.getElementById('btn-utilities-clear-all'),
    configActionBar: document.getElementById('config-action-bar'),
    configBarDot: document.getElementById('config-bar-dot'),
    configBarLabel: document.getElementById('config-bar-label'),
    btnDiscardConfig: document.getElementById('btn-discard-config'),
    btnSaveConfig: document.getElementById('btn-save-config'),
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
    cfgSMBURL: document.getElementById('cfg-smb-url'),
    btnSMBAutofill: document.getElementById('btn-smb-autofill'),
    btnSMBAutoshare: document.getElementById('btn-smb-autoshare'),
    smbDetectBadge: document.getElementById('smb-detect-badge'),
    cfgSMBUser: document.getElementById('cfg-smb-user'),
    cfgSMBPass: document.getElementById('cfg-smb-pass'),
    smbPassSavedRow: document.getElementById('smb-pass-saved-row'),
    cfgSMBClearPass: document.getElementById('cfg-smb-clear-pass'),
    smbSetupBox: document.getElementById('smb-setup-box'),
    smbSetupCmd: document.getElementById('smb-setup-cmd'),
    btnSMBCopyCmd: document.getElementById('btn-smb-copy-cmd'),

    cfgMCEnabled: document.getElementById('cfg-mc-enabled'),
    mcStatusBadge: document.getElementById('mc-status-badge'),
    mcNotes: document.getElementById('mc-notes'),
    mcFields: document.getElementById('mc-fields'),
    cfgMCMin: document.getElementById('cfg-mc-min'),
    cfgMCWait: document.getElementById('cfg-mc-wait'),
    cfgMCPort: document.getElementById('cfg-mc-port'),
    cfgMCBitrate: document.getElementById('cfg-mc-bitrate'),

    multicastBanner: document.getElementById('multicast-banner'),
    multicastBannerBadge: document.getElementById('multicast-banner-badge'),
    multicastBannerText: document.getElementById('multicast-banner-text'),
    btnMulticastStart: document.getElementById('btn-multicast-start'),
    btnMulticastCancel: document.getElementById('btn-multicast-cancel'),
    cfgPiEnabled: document.getElementById('cfg-pi-enabled'),
    piRunnerBadge: document.getElementById('pi-runner-badge'),
    piRunnerWarn: document.getElementById('pi-runner-warn'),
    piFields: document.getElementById('pi-fields'),
    piPostActionWarn: document.getElementById('pi-postaction-warn'),
    cfgPiHook: document.getElementById('cfg-pi-hook'),
    cfgPiNIC: document.getElementById('cfg-pi-nic'),
    cfgPiOnlineDrivers: document.getElementById('cfg-pi-online-drivers'),
    cfgPiDriverPack: document.getElementById('cfg-pi-driver-pack'),
    cfgPiTool: document.getElementById('cfg-pi-tool'),
    btnAddModelRule: document.getElementById('btn-add-model-rule'),
    dmiModelsDatalist: document.getElementById('dmi-models-datalist'),
    cfgPiModelRules: document.getElementById('cfg-pi-model-rules'),
    cfgPiWingetPresets: document.getElementById('cfg-pi-winget-presets'),
    cfgPiWingetCustom: document.getElementById('cfg-pi-winget-custom'),
    btnAddOnlineInstaller: document.getElementById('btn-add-online-installer'),
    cfgPiOnlineInstallers: document.getElementById('cfg-pi-online-installers'),
    cfgPiBuiltinTasks: document.getElementById('cfg-pi-builtin-tasks'),
    cfgPiScripts: document.getElementById('cfg-pi-scripts'),
    cfgPiReboot: document.getElementById('cfg-pi-reboot'),
    cfgPiKeep: document.getElementById('cfg-pi-keep'),
    cfgAutoApprove: document.getElementById('cfg-auto-approve'),
    autoApproveHint: document.getElementById('auto-approve-hint'),
    safetyBox: document.querySelector('.safety-box'),
    configFeedback: document.getElementById('config-feedback'),

    pluginList: document.getElementById('plugin-list'),
    winpeList: document.getElementById('winpe-list'),

    kpiValues: {
      total: document.querySelector('[data-kpi="total"]'),
      pending: document.querySelector('[data-kpi="pending"]'),
      queued: document.querySelector('[data-kpi="queued"]'),
      active: document.querySelector('[data-kpi="active"]'),
      post_install: document.querySelector('[data-kpi="post_install"]'),
      completed: document.querySelector('[data-kpi="completed"]'),
    },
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
    navItems: Array.from(document.querySelectorAll('.nav-item[data-nav]')),
    secClients: document.getElementById('section-clients'),
    secConfig: document.getElementById('section-config'),
    secPlugins: document.getElementById('section-plugins'),
    secLogs: document.getElementById('section-logs'),
    secConsole: document.getElementById('section-console'),
    consoleLineCount: document.getElementById('console-line-count'),
    consoleFilterInput: document.getElementById('console-filter-input'),
    consoleAutoScroll: document.getElementById('console-autoscroll'),
    btnConsoleCopy: document.getElementById('btn-console-copy'),
    btnConsoleClear: document.getElementById('btn-console-clear'),
    consoleLogView: document.getElementById('console-log-view'),

    logModal: document.getElementById('log-modal'),
    logModalTitle: document.getElementById('log-modal-title'),
    logModalMeta: document.getElementById('log-modal-meta'),
    logModalNotice: document.getElementById('log-modal-notice'),
    logModalBody: document.getElementById('log-modal-body'),
    btnLogRefresh: document.getElementById('btn-log-refresh'),
    btnLogClose: document.getElementById('btn-log-close'),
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

  function normalizeConsoleLevelClass(level) {
    if (level === 'ok' || level === 'warn' || level === 'err') {
      return `log-${level}`;
    }
    return 'log-info';
  }

  function createConsoleLineElement(entry) {
    const row = document.createElement('div');
    row.className = 'console-line';

    const timeEl = document.createElement('span');
    timeEl.className = 'log-time';
    timeEl.textContent = entry.timestamp ? `[${entry.timestamp}]` : '';

    const msgEl = document.createElement('span');
    msgEl.className = normalizeConsoleLevelClass(entry.level);
    msgEl.textContent = String(entry.message || '');

    row.appendChild(timeEl);
    row.appendChild(msgEl);
    return row;
  }

  function updateConsoleLineCount(filteredCount, totalCount) {
    if (!els.consoleLineCount) return;
    const hasFilter = Boolean(String(state.consoleFilter || '').trim());
    els.consoleLineCount.textContent = hasFilter
      ? `${filteredCount} / ${totalCount} dòng`
      : `${totalCount} dòng`;
  }

  function scrollConsoleToBottom() {
    if (els.consoleLogView && state.consoleAutoScroll) {
      els.consoleLogView.scrollTop = els.consoleLogView.scrollHeight;
    }
  }

  function renderConsoleLogs() {
    if (!els.consoleLogView) return;
    const filtered = filterConsoleEntries(state.consoleEntries, state.consoleFilter);
    updateConsoleLineCount(filtered.length, state.consoleEntries.length);

    els.consoleLogView.textContent = '';
    if (filtered.length === 0) {
      const empty = document.createElement('div');
      empty.className = 'console-empty';
      empty.textContent = state.consoleEntries.length === 0
        ? 'Chưa có log console nào từ máy chủ.'
        : 'Không có dòng log nào khớp với từ khóa lọc.';
      els.consoleLogView.appendChild(empty);
      return;
    }

    const frag = document.createDocumentFragment();
    for (const entry of filtered) {
      frag.appendChild(createConsoleLineElement(entry));
    }
    els.consoleLogView.appendChild(frag);
    scrollConsoleToBottom();
  }

  function handleIncomingConsoleEntry(entry) {
    const prevLen = state.consoleEntries.length;
    const prevLastSeq = prevLen > 0 ? Number(state.consoleEntries[prevLen - 1].seq) : 0;
    const nextEntries = appendConsoleEntry(state.consoleEntries, entry, state.consoleMaxEntries);
    if (nextEntries.length === prevLen && prevLen > 0 && Number(nextEntries[nextEntries.length - 1].seq) === prevLastSeq) {
      return;
    }
    state.consoleEntries = nextEntries;
    renderConsoleLogs();
  }

  async function loadConsoleLogs() {
    try {
      const data = await apiRequest('/api/console/logs');
      const maxEntries = Number(data && data.max_entries);
      if (Number.isFinite(maxEntries) && maxEntries > 0) {
        state.consoleMaxEntries = maxEntries;
      }
      state.consoleEntries = Array.isArray(data && data.entries) ? data.entries : [];
      renderConsoleLogs();
    } catch (_) {
      // Ignore transient error; SSE reconnect or next load will refresh.
    }
  }

  function syncConfigDirtyIndicators() {
    if (els.configDirtyBadge) {
      els.configDirtyBadge.classList.toggle('hidden', !state.configDirty);
    }
    if (els.overviewDirtyBadge) {
      els.overviewDirtyBadge.classList.toggle('hidden', !state.configDirty);
    }
    if (els.navConfigDot) {
      els.navConfigDot.classList.toggle('hidden', !shouldShowConfigNavDot(state.configDirty, state.activeTab));
    }
    if (els.configActionBar) {
      els.configActionBar.classList.toggle('is-dirty', state.configDirty);
    }
    if (els.configBarDot) {
      els.configBarDot.className = `status-dot ${state.configDirty ? 'dot-warn' : 'dot-on'}`;
    }
    if (els.configBarLabel) {
      els.configBarLabel.textContent = state.configDirty
        ? 'Có thay đổi chưa lưu (Ctrl+S để lưu)'
        : 'Đã đồng bộ với máy chủ';
    }
    if (els.btnDiscardConfig) {
      els.btnDiscardConfig.disabled = !state.configDirty;
    }
  }

  function setConfigDirty(dirty) {
    state.configDirty = dirty;
    if (dirty && els.configFeedback) {
      els.configFeedback.textContent = '';
      els.configFeedback.className = 'feedback-text';
    }
    syncConfigDirtyIndicators();
  }

  function updateImageWarning() {
    if (!state.snapshot) return;
    const msg = buildImageWarning(state.snapshot.images, els.cfgImage.value);
    if (msg) {
      els.imageWarning.textContent = msg;
      els.imageWarning.classList.remove('hidden');
    } else {
      els.imageWarning.classList.add('hidden');
    }
  }

  function syncLayoutInputs() {
    els.cfgCSize.disabled = els.cfgLayout.value === 'full_c';
  }

  function syncHostnameInputs() {
    const enabled = els.cfgAssignHost.checked;
    els.cfgHostPrefix.disabled = !enabled;
    els.cfgHostStart.disabled = !enabled;
  }

  function syncSMBInputs() {
    if (!els.cfgSMBURL) return;
    const hasURL = Boolean(String(els.cfgSMBURL.value || '').trim());
    if (els.cfgSMBUser) els.cfgSMBUser.disabled = !hasURL;
    if (els.cfgSMBPass) els.cfgSMBPass.disabled = !hasURL || Boolean(els.cfgSMBClearPass && els.cfgSMBClearPass.checked);
  }

  function syncMulticastInputs() {
    if (!els.cfgMCEnabled) return;
    const enabled = els.cfgMCEnabled.checked;
    const controls = [els.cfgMCMin, els.cfgMCWait, els.cfgMCPort, els.cfgMCBitrate];
    for (const ctrl of controls) {
      if (ctrl) ctrl.disabled = !enabled;
    }
    if (els.mcFields) els.mcFields.classList.toggle('is-disabled', !enabled);
  }

  function renderSMBAndMulticast(snap) {
    const c = snap.config || {};
    const det = snap.smb_detection || {};
    const mc = snap.multicast || {};

    if (!state.configDirty) {
      if (els.cfgSMBURL) els.cfgSMBURL.value = c.smb_share_url || '';
      if (els.cfgSMBUser) els.cfgSMBUser.value = c.smb_username || '';
      if (els.cfgSMBPass) els.cfgSMBPass.value = '';
      if (els.cfgSMBClearPass) els.cfgSMBClearPass.checked = false;

      if (els.cfgMCEnabled) els.cfgMCEnabled.checked = Boolean(c.multicast_enabled);
      if (els.cfgMCMin) els.cfgMCMin.value = c.multicast_min_clients || 2;
      if (els.cfgMCWait) els.cfgMCWait.value = c.multicast_wait_sec || 30;
      if (els.cfgMCPort) els.cfgMCPort.value = c.multicast_port_base || 9000;
      if (els.cfgMCBitrate) els.cfgMCBitrate.value = c.multicast_max_bitrate || '';
    }

    if (els.smbPassSavedRow) {
      els.smbPassSavedRow.classList.toggle('hidden', !c.has_smb_password);
    }

    if (els.smbDetectBadge) {
      if (det.detected_url) {
        els.smbDetectBadge.textContent = `Đã phát hiện: ${det.detected_url}`;
        els.smbDetectBadge.className = 'badge badge-standalone';
      } else {
        els.smbDetectBadge.textContent = 'Chưa share images/';
        els.smbDetectBadge.className = 'badge badge-proxy';
      }
    }

    if (els.smbSetupBox && els.smbSetupCmd) {
      if (!det.detected_url && det.setup_command) {
        els.smbSetupCmd.textContent = det.setup_command;
        els.smbSetupBox.classList.remove('hidden');
      } else {
        els.smbSetupBox.classList.add('hidden');
      }
    }

    if (els.mcStatusBadge) {
      if (mc.available) {
        els.mcStatusBadge.textContent = mc.active ? `Đang phát (${mc.session_id || 'wave'})` : 'udp-sender sẵn sàng';
        els.mcStatusBadge.className = 'badge badge-standalone';
      } else {
        els.mcStatusBadge.textContent = 'Thiếu udp-sender';
        els.mcStatusBadge.className = 'badge badge-proxy';
      }
    }
    if (els.mcNotes && mc.notes) {
      els.mcNotes.textContent = mc.notes;
    }

    const banner = formatMulticastBanner(c, mc);
    if (els.multicastBanner) {
      els.multicastBanner.classList.toggle('hidden', !banner.visible);
      if (els.multicastBannerBadge) {
        els.multicastBannerBadge.textContent = banner.active ? 'Multicast đang phát' : 'Multicast chờ đợt';
        els.multicastBannerBadge.className = `badge ${banner.active ? 'badge-standalone' : 'badge-proxy'}`;
      }
      if (els.multicastBannerText) {
        els.multicastBannerText.textContent = banner.text;
      }
      if (els.btnMulticastStart) {
        els.btnMulticastStart.classList.toggle('hidden', banner.active);
        els.btnMulticastStart.disabled = !banner.canStart;
      }
      if (els.btnMulticastCancel) {
        els.btnMulticastCancel.classList.toggle('hidden', !banner.canCancel);
      }
    }
  }

  function getSelectedPostInstallScripts() {
    return Array.from(els.cfgPiScripts.querySelectorAll('input[type="checkbox"]:checked'))
      .map((cb) => cb.value)
      .filter(Boolean);
  }

  function getSelectedBuiltinTasks() {
    if (!els.cfgPiBuiltinTasks) return [];
    return Array.from(els.cfgPiBuiltinTasks.querySelectorAll('input[type="checkbox"]:checked'))
      .map((cb) => cb.value)
      .filter(Boolean);
  }

  function getSelectedWingetPresets() {
    if (!els.cfgPiWingetPresets) return [];
    return Array.from(els.cfgPiWingetPresets.querySelectorAll('input[type="checkbox"]:checked'))
      .map((cb) => cb.value)
      .filter(Boolean);
  }

  function getEditedOnlineInstallers() {
    if (!els.cfgPiOnlineInstallers) return [];
    return Array.from(els.cfgPiOnlineInstallers.querySelectorAll('.pi-installer-row')).map((row) => ({
      name: (row.querySelector('.pi-inst-name') || {}).value || '',
      url: (row.querySelector('.pi-inst-url') || {}).value || '',
      silent_args: (row.querySelector('.pi-inst-args') || {}).value || '',
      sha256: (row.querySelector('.pi-inst-sha256') || {}).value || '',
    }));
  }

  function getEditedModelDriverRules() {
    return Array.from(els.cfgPiModelRules.querySelectorAll('.pi-rule-row')).map((row) => {
      const patternInput = row.querySelector('.pi-rule-pattern');
      const packSelect = row.querySelector('.pi-rule-pack');
      return {
        model_pattern: patternInput ? patternInput.value : '',
        driver_pack: packSelect ? packSelect.value : '',
      };
    });
  }

  function syncPostInstallInputs() {
    const enabled = els.cfgPiEnabled.checked;
    const controls = [
      els.cfgPiHook,
      els.cfgPiNIC,
      els.cfgPiOnlineDrivers,
      els.cfgPiDriverPack,
      els.cfgPiTool,
      els.btnAddModelRule,
      els.cfgPiWingetCustom,
      els.btnAddOnlineInstaller,
      els.cfgPiReboot,
      els.cfgPiKeep,
    ];
    for (const ctrl of controls) {
      if (ctrl) ctrl.disabled = !enabled;
    }
    for (const el of els.cfgPiModelRules.querySelectorAll('input, select, button')) {
      el.disabled = !enabled;
    }
    if (els.cfgPiWingetPresets) {
      for (const cb of els.cfgPiWingetPresets.querySelectorAll('input[type="checkbox"]')) {
        cb.disabled = !enabled;
      }
    }
    if (els.cfgPiOnlineInstallers) {
      for (const el of els.cfgPiOnlineInstallers.querySelectorAll('input, button')) {
        el.disabled = !enabled;
      }
    }
    if (els.cfgPiBuiltinTasks) {
      for (const ctrl of els.cfgPiBuiltinTasks.querySelectorAll('input[type="checkbox"], button')) {
        ctrl.disabled = !enabled;
      }
    }
    for (const cb of els.cfgPiScripts.querySelectorAll('input[type="checkbox"]')) {
      cb.disabled = !enabled;
    }
    els.piFields.classList.toggle('is-disabled', !enabled);
    if (els.piUtilitiesFields) {
      els.piUtilitiesFields.classList.toggle('is-disabled', !enabled);
    }
    if (els.piUtilitiesEnableBanner) {
      els.piUtilitiesEnableBanner.classList.toggle('hidden', enabled);
    }
    const warn = enabled && els.cfgPostAction.value !== 'reboot';
    els.piPostActionWarn.classList.toggle('hidden', !warn);
    if (els.piRunnerWarn) {
      const runnerInfo = formatWindowsRunnerBadge(state.snapshot && state.snapshot.windows_runner);
      const showRunnerWarn = enabled && !runnerInfo.available;
      els.piRunnerWarn.textContent = runnerInfo.warningText;
      els.piRunnerWarn.classList.toggle('hidden', !showRunnerWarn);
    }
    syncUtilitiesStatus();
  }

  function syncUtilitiesStatus() {
    const enabled = Boolean(els.cfgPiEnabled && els.cfgPiEnabled.checked);
    if (els.cfgPiTabBadge) {
      els.cfgPiTabBadge.textContent = enabled ? 'Bật' : 'Tắt';
      els.cfgPiTabBadge.classList.toggle('is-on', enabled);
    }
    if (!els.cfgPiBuiltinTasks) return;

    const allCheckboxes = Array.from(els.cfgPiBuiltinTasks.querySelectorAll('input[type="checkbox"]'));
    const total = allCheckboxes.length;
    const selected = allCheckboxes.filter((cb) => cb.checked).length;

    if (els.cfgUtilitiesCount) {
      els.cfgUtilitiesCount.textContent = `${selected}/${total}`;
      els.cfgUtilitiesCount.classList.toggle('is-on', enabled && selected > 0);
    }
    if (els.cfgUtilitiesSummary) {
      els.cfgUtilitiesSummary.textContent = selected > 0
        ? `Đã chọn ${selected}/${total} tiện ích Windows. Chỉ chạy đúng các mục bạn tích chọn.`
        : 'Chưa chọn tiện ích nào. Chỉ chạy đúng các mục bạn tích chọn (không cài đồng loạt).';
    }
    if (els.btnUtilitiesClearAll) {
      els.btnUtilitiesClearAll.disabled = !enabled || selected === 0;
    }
    for (const groupEl of els.cfgPiBuiltinTasks.querySelectorAll('.pi-task-group')) {
      const groupCbs = Array.from(groupEl.querySelectorAll('input[type="checkbox"]'));
      const gSel = groupCbs.filter((cb) => cb.checked).length;
      const countEl = groupEl.querySelector('.pi-task-group-count');
      if (countEl) {
        countEl.textContent = `(${gSel}/${groupCbs.length})`;
      }
    }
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

  function renderModelRuleRow(rule, drivers) {
    const row = document.createElement('div');
    row.className = 'pi-rule-row';

    const patternInput = document.createElement('input');
    patternInput.type = 'text';
    patternInput.className = 'pi-rule-pattern';
    patternInput.setAttribute('list', 'dmi-models-datalist');
    patternInput.placeholder = 'VD: HP Compaq 6000 Pro';
    patternInput.maxLength = MAX_MODEL_PATTERN_BYTES;
    patternInput.value = (rule && rule.model_pattern) || '';

    const packSelect = document.createElement('select');
    packSelect.className = 'pi-rule-pack';
    populateSelectOptions(packSelect, drivers, '-- Chọn gói driver --', (rule && rule.driver_pack) || '');

    const removeBtn = document.createElement('button');
    removeBtn.type = 'button';
    removeBtn.className = 'btn btn-ghost btn-sm pi-rule-remove';
    removeBtn.textContent = 'Xóa';
    removeBtn.title = 'Xóa quy tắc';

    row.appendChild(patternInput);
    row.appendChild(packSelect);
    row.appendChild(removeBtn);
    return row;
  }

  function renderModelDriverRules(rules, drivers) {
    els.cfgPiModelRules.innerHTML = '';
    const list = Array.isArray(rules) ? rules : [];
    if (list.length === 0) {
      const empty = document.createElement('span');
      empty.className = 'muted';
      empty.textContent = EMPTY_MESSAGES.modelRulesText;
      els.cfgPiModelRules.appendChild(empty);
      return;
    }
    for (const rule of list) {
      els.cfgPiModelRules.appendChild(renderModelRuleRow(rule, drivers));
    }
  }

  function renderOnlineInstallerRow(inst) {
    const row = document.createElement('div');
    row.className = 'pi-installer-row';

    const line1 = document.createElement('div');
    line1.className = 'pi-installer-line';

    const nameInput = document.createElement('input');
    nameInput.type = 'text';
    nameInput.className = 'pi-inst-name';
    nameInput.placeholder = 'Tên (VD: 7zip.msi)';
    nameInput.maxLength = 128;
    nameInput.value = (inst && inst.name) || '';

    const urlInput = document.createElement('input');
    urlInput.type = 'text';
    urlInput.className = 'pi-inst-url';
    urlInput.placeholder = 'https://example.com/setup.msi';
    urlInput.value = (inst && inst.url) || '';

    const removeBtn = document.createElement('button');
    removeBtn.type = 'button';
    removeBtn.className = 'btn btn-ghost btn-sm pi-inst-remove';
    removeBtn.textContent = 'Xóa';
    removeBtn.title = 'Xóa link tải';

    line1.appendChild(nameInput);
    line1.appendChild(urlInput);
    line1.appendChild(removeBtn);

    const line2 = document.createElement('div');
    line2.className = 'pi-installer-line pi-installer-line-sub';

    const argsInput = document.createElement('input');
    argsInput.type = 'text';
    argsInput.className = 'pi-inst-args mono';
    argsInput.placeholder = 'Silent args cho .exe (VD: /S)';
    argsInput.maxLength = 256;
    argsInput.value = (inst && inst.silent_args) || '';

    const shaInput = document.createElement('input');
    shaInput.type = 'text';
    shaInput.className = 'pi-inst-sha256 mono';
    shaInput.placeholder = 'SHA-256 (tùy chọn, 64 hex)';
    shaInput.maxLength = 64;
    shaInput.value = (inst && inst.sha256) || '';

    line2.appendChild(argsInput);
    line2.appendChild(shaInput);

    row.appendChild(line1);
    row.appendChild(line2);
    return row;
  }

  function renderOnlineInstallers(items) {
    if (!els.cfgPiOnlineInstallers) return;
    els.cfgPiOnlineInstallers.innerHTML = '';
    const list = Array.isArray(items) ? items : [];
    if (list.length === 0) {
      const empty = document.createElement('span');
      empty.className = 'muted';
      empty.textContent = EMPTY_MESSAGES.onlineInstallersText;
      els.cfgPiOnlineInstallers.appendChild(empty);
      return;
    }
    for (const item of list) {
      els.cfgPiOnlineInstallers.appendChild(renderOnlineInstallerRow(item));
    }
  }

  function syncDMIModelsDatalist(clients) {
    const models = [];
    const seen = new Set();
    for (const c of clients || []) {
      const m = String(c?.registration?.model || '').trim();
      if (!m) continue;
      const key = m.toLowerCase();
      if (seen.has(key)) continue;
      seen.add(key);
      models.push(m);
    }
    models.sort((a, b) => a.localeCompare(b));
    const key = JSON.stringify(models);
    if (key === state.lastDMIModelsKey) return;
    state.lastDMIModelsKey = key;

    els.dmiModelsDatalist.innerHTML = '';
    for (const m of models) {
      const opt = document.createElement('option');
      opt.value = m;
      els.dmiModelsDatalist.appendChild(opt);
    }
  }

  function renderPostInstallConfig(snap) {
    const runnerInfo = formatWindowsRunnerBadge(snap.windows_runner);
    if (els.piRunnerBadge) {
      els.piRunnerBadge.textContent = runnerInfo.badgeText;
      els.piRunnerBadge.className = runnerInfo.badgeClass;
      els.piRunnerBadge.title = snap.windows_runner && snap.windows_runner.sha256
        ? `SHA-256: ${snap.windows_runner.sha256.slice(0, 16)}... (${snap.windows_runner.source || 'auto'})`
        : runnerInfo.warningText;
    }

    const catalog = snap.post_install || { drivers: [], tools: [], scripts: [], builtin_tasks: [], winget_presets: [] };
    const drivers = catalog.drivers || [];
    const nicZips = drivers.filter((d) => d.is_archive);
    const tools = catalog.tools || [];
    const scripts = catalog.scripts || [];
    const builtinTasks = catalog.builtin_tasks || [];
    const wingetPresets = catalog.winget_presets || [];
    const piCfg = (snap.config && snap.config.post_install) || {};

    const selNIC = state.configDirty ? els.cfgPiNIC.value : (piCfg.nic_driver_pack || '');
    const selDriver = state.configDirty ? els.cfgPiDriverPack.value : (piCfg.driver_pack || '');
    const selTool = state.configDirty ? els.cfgPiTool.value : (piCfg.driver_tool || '');
    const selScripts = state.configDirty ? getSelectedPostInstallScripts() : (piCfg.scripts || []);
    const selBuiltinTasks = state.configDirty ? getSelectedBuiltinTasks() : (piCfg.builtin_tasks || []);
    const selModelRules = state.configDirty ? getEditedModelDriverRules() : (piCfg.driver_model_rules || []);
    const selWinget = state.configDirty
      ? parseWingetPackages(getSelectedWingetPresets(), els.cfgPiWingetCustom ? els.cfgPiWingetCustom.value : '').packages
      : (piCfg.winget_packages || []);
    const selOnlineInstallers = state.configDirty ? getEditedOnlineInstallers() : (piCfg.online_installers || []);

    const catalogKey = JSON.stringify({ drivers, tools, scripts, builtinTasks, wingetPresets });
    const renderKey = JSON.stringify({ catalogKey, selNIC, selDriver, selTool, selScripts, selBuiltinTasks, selModelRules, selWinget, selOnlineInstallers });
    const shouldRebuild = state.configDirty
      ? catalogKey !== state.lastPostInstallCatalogKey
      : renderKey !== state.lastPostInstallKey;

    if (shouldRebuild) {
      populateSelectOptions(els.cfgPiNIC, nicZips, '-- Không dùng (Windows có sẵn LAN) --', selNIC);
      populateSelectOptions(els.cfgPiDriverPack, drivers, '-- Không chọn --', selDriver);
      populateSelectOptions(els.cfgPiTool, tools, '-- Không chọn (ví dụ: SDIO) --', selTool);
      renderModelDriverRules(selModelRules, drivers);
      renderOnlineInstallers(selOnlineInstallers);

      if (els.cfgPiWingetPresets) {
        const presetIDSet = new Set(wingetPresets.map((p) => String(p.id || '').toLowerCase()));
        const selectedWingetSet = new Set(selWinget.map((id) => String(id || '').toLowerCase()));
        if (wingetPresets.length === 0) {
          els.cfgPiWingetPresets.innerHTML = `<span class="muted">${escapeHTML(EMPTY_MESSAGES.wingetPresetsText)}</span>`;
        } else {
          els.cfgPiWingetPresets.innerHTML = wingetPresets.map((p) => {
            const checked = selectedWingetSet.has(String(p.id || '').toLowerCase()) ? 'checked' : '';
            const titleAttr = p.description ? ` title="${escapeHTML(p.description)}"` : '';
            return `
              <label class="checkbox-row"${titleAttr}>
                <input type="checkbox" value="${escapeHTML(p.id)}" ${checked}>
                <span>${escapeHTML(p.title)}</span>
                <span class="muted mono">(${escapeHTML(p.id)})</span>
              </label>
            `;
          }).join('');
        }
        if (els.cfgPiWingetCustom && !state.configDirty) {
          const customOnly = selWinget.filter((id) => !presetIDSet.has(String(id || '').toLowerCase()));
          els.cfgPiWingetCustom.value = customOnly.join(', ');
        }
      }

      if (els.cfgPiBuiltinTasks) {
        const selectedTasks = new Set(selBuiltinTasks);
        const groups = groupBuiltinTasks(builtinTasks);
        if (groups.length === 0) {
          els.cfgPiBuiltinTasks.innerHTML = `<span class="muted">${escapeHTML(EMPTY_MESSAGES.builtinTasksText)}</span>`;
        } else {
          els.cfgPiBuiltinTasks.innerHTML = groups.map((g) => {
            const itemsHTML = g.tasks.map((t) => {
              const checked = selectedTasks.has(t.id) ? 'checked' : '';
              const titleAttr = t.description ? ` title="${escapeHTML(t.description)}"` : '';
              return `
                <label class="checkbox-row"${titleAttr}>
                  <input type="checkbox" value="${escapeHTML(t.id)}" ${checked}>
                  <span>${escapeHTML(t.title)}</span>
                </label>
              `;
            }).join('');
            return `
              <div class="pi-task-group" data-task-group="${escapeHTML(g.key)}">
                <div class="pi-task-group-head">
                  <div class="pi-task-group-title-wrap">
                    <span class="pi-task-group-title">${escapeHTML(g.label)}</span>
                    <span class="pi-task-group-count tabular-nums"></span>
                  </div>
                  <div class="pi-task-group-actions">
                    <button type="button" class="btn btn-ghost btn-sm pi-group-select-all">Chọn nhóm</button>
                    <button type="button" class="btn btn-ghost btn-sm pi-group-clear">Bỏ nhóm</button>
                  </div>
                </div>
                ${itemsHTML}
              </div>
            `;
          }).join('');
        }
      }

      const selectedSet = new Set(selScripts);
      const knownScriptNames = new Set(scripts.map((s) => s.name));
      const missingScripts = selScripts.filter((name) => name && !knownScriptNames.has(name));

      if (scripts.length === 0 && missingScripts.length === 0) {
        els.cfgPiScripts.innerHTML = `<span class="muted">${escapeHTML(EMPTY_MESSAGES.scriptsText)}</span>`;
      } else {
        const itemsHTML = scripts.map((s) => {
          const checked = selectedSet.has(s.name) ? 'checked' : '';
          const titleAttr = s.notes ? ` title="${escapeHTML(s.notes)}"` : '';
          const isMSI = String(s.name || '').toLowerCase().endsWith('.msi');
          const tagHTML = isMSI ? ' <span class="badge badge-standalone">MSI silent</span>' : '';
          return `
            <label class="checkbox-row"${titleAttr}>
              <input type="checkbox" value="${escapeHTML(s.name)}" ${checked}>
              <span class="mono">${escapeHTML(s.name)}</span>${tagHTML}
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
      if (els.cfgPiOnlineDrivers) els.cfgPiOnlineDrivers.checked = Boolean(piCfg.online_drivers);
      els.cfgPiReboot.checked = Boolean(piCfg.reboot_after);
      els.cfgPiKeep.checked = Boolean(piCfg.keep_staged_files);
    }
  }

  function renderTopBar(snap) {
    const ip = snap.server_ip || window.location.hostname;
    const port = snap.http_port || window.location.port || '80';
    els.serverAddr.textContent = `${ip}:${port}`;

    const isProxy = snap.dhcp_mode !== 'standalone';
    els.dhcpBadge.textContent = isProxy ? 'ProxyDHCP' : 'Standalone DHCP';
    els.dhcpBadge.className = `badge ${isProxy ? 'badge-proxy' : 'badge-standalone'}`;

    els.pxeDot.className = `status-dot ${snap.pxe_active ? 'dot-on' : 'dot-off'}`;
    els.pxeStatus.textContent = snap.pxe_active ? 'Đang chạy' : 'Tắt (-no-pxe)';
  }

  function applySummaryCell(valueEl, metaEl, item) {
    if (valueEl) {
      valueEl.textContent = item.value;
      valueEl.title = item.value;
      valueEl.classList.remove('tone-ok', 'tone-warn', 'tone-danger');
      if (item.tone && item.tone !== 'neutral') {
        valueEl.classList.add(`tone-${item.tone}`);
      }
    }
    if (metaEl) {
      metaEl.textContent = item.meta;
      metaEl.title = item.meta;
    }
  }

  function renderOverviewConfigSummary(snap) {
    if (!els.secOverviewSummary) return;
    const summary = summarizeActiveConfig(snap);
    applySummaryCell(els.ovCfgImage, els.ovCfgImageMeta, summary.image);
    applySummaryCell(els.ovCfgDeploy, els.ovCfgDeployMeta, summary.deploy);
    applySummaryCell(els.ovCfgTransfer, els.ovCfgTransferMeta, summary.transfer);
    applySummaryCell(els.ovCfgPostInstall, els.ovCfgPostInstallMeta, summary.postInstall);
  }

  function renderConfig(snap) {
    renderOverviewConfigSummary(snap);
    const images = snap.images || [];
    const currentSelected = state.configDirty ? els.cfgImage.value : (snap.config.image_name || '');
    const imagesKey = JSON.stringify(images.map((i) => [i.name, i.size_bytes, i.engine, i.engine_ready]));

    if (imagesKey !== state.lastImagesKey) {
      els.cfgImage.innerHTML = '';
      if (images.length === 0) {
        const opt = document.createElement('option');
        opt.value = '';
        opt.textContent = EMPTY_MESSAGES.imagesOption;
        els.cfgImage.appendChild(opt);
      } else {
        for (const img of images) {
          const opt = document.createElement('option');
          opt.value = img.name;
          const warnTag = img.engine_ready ? '' : ' [THIẾU PLUGIN]';
          opt.textContent = `${img.name} (${formatBytes(img.size_bytes)} • ${img.engine})${warnTag}`;
          els.cfgImage.appendChild(opt);
        }
      }
      state.lastImagesKey = imagesKey;
    }

    if (images.length > 0) {
      if (currentSelected && images.some((i) => i.name === currentSelected)) {
        els.cfgImage.value = currentSelected;
      } else if (!state.configDirty) {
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

    renderSMBAndMulticast(snap);
    renderPostInstallConfig(snap);
    syncLayoutInputs();
    syncHostnameInputs();
    syncSMBInputs();
    syncMulticastInputs();
    syncPostInstallInputs();
    updateImageWarning();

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
    if (snap.multicast) {
      const mc = snap.multicast;
      const li = document.createElement('li');
      li.className = 'plugin-item';
      li.title = mc.notes || '';
      li.innerHTML = `
        <span>Multicast (udp-sender)</span>
        <span class="${mc.available ? 'plugin-ok' : 'plugin-miss'}">${mc.available ? 'Sẵn sàng' : 'Chưa cài'}</span>
      `;
      els.pluginList.appendChild(li);
    }
    if (snap.windows_runner) {
      const wr = snap.windows_runner;
      const li = document.createElement('li');
      li.className = 'plugin-item';
      li.title = wr.available ? `${wr.source || 'auto'} • ${formatBytes(wr.size_bytes)}` : 'Cần build hoặc chép lan-deploy.exe để dùng Post-Install';
      li.innerHTML = `
        <span>Windows Post-Install Runner (lan-deploy.exe)</span>
        <span class="${wr.available ? 'plugin-ok' : 'plugin-miss'}">${wr.available ? 'Sẵn sàng' : 'Thiếu file'}</span>
      `;
      els.pluginList.appendChild(li);
    }

    const isos = snap.winpe_isos || [];
    if (isos.length === 0) {
      els.winpeList.innerHTML = `<span class="muted">${escapeHTML(EMPTY_MESSAGES.winpeText)}</span>`;
    } else {
      els.winpeList.innerHTML = isos
        .map((iso) => `<span class="chip">${escapeHTML(iso)}</span>`)
        .join('');
    }
  }

  function renderClients(snap) {
    const clients = snap.clients || [];
    syncDMIModelsDatalist(clients);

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

    const stats = computeClientStats(clients, snap.max_slots);
    if (els.kpiValues.total) els.kpiValues.total.textContent = String(stats.total);
    if (els.kpiValues.pending) els.kpiValues.pending.textContent = String(stats.pending);
    if (els.kpiValues.queued) els.kpiValues.queued.textContent = String(stats.queued);
    if (els.kpiValues.active) els.kpiValues.active.textContent = stats.activeDisplay;
    if (els.kpiValues.post_install) els.kpiValues.post_install.textContent = String(stats.postInstall);
    if (els.kpiValues.completed) els.kpiValues.completed.textContent = String(stats.completed);

    if (els.navClientsCount) {
      els.navClientsCount.textContent = String(stats.pending);
      els.navClientsCount.classList.toggle('hidden', stats.pending === 0);
    }
    els.btnApproveAll.disabled = stats.pending === 0;

    if (clients.length === 0) {
      els.clientsTbody.innerHTML = `<tr class="empty-row"><td colspan="6">${EMPTY_MESSAGES.clientsHTML}</td></tr>`;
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
      if (c.has_postinstall_log) {
        const displayName = c.assigned_hostname || reg.mac || c.id;
        actionButtons.push(
          `<button class="btn btn-outline btn-sm" data-action="view-log" data-client-id="${escapeHTML(c.id)}" data-client-label="${escapeHTML(displayName)}">Xem log</button>`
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

  const logModalCtrl = createLogModalController({
    fetchLog: (clientId) => apiRequest(`/api/clients/${encodeURIComponent(clientId)}/logs`),
    onRender: ({ open, title, metaText, noticeText, bodyText, loading }) => {
      els.logModal.classList.toggle('hidden', !open);
      els.logModalTitle.textContent = title;
      els.logModalMeta.textContent = metaText;
      if (noticeText) {
        els.logModalNotice.textContent = noticeText;
        els.logModalNotice.classList.remove('hidden');
      } else {
        els.logModalNotice.classList.add('hidden');
      }
      els.logModalBody.textContent = bodyText;
      els.btnLogRefresh.disabled = Boolean(loading);
    },
  });

  async function refreshSnapshot() {
    const snap = await apiRequest('/api/snapshot');
    applySnapshot(snap);
    return snap;
  }

  function discardConfigChanges() {
    if (!state.snapshot) {
      setConfigDirty(false);
      return;
    }
    setConfigDirty(false);
    state.lastPostInstallKey = '';
    if (els.cfgSMBPass) els.cfgSMBPass.value = '';
    if (els.cfgSMBClearPass) els.cfgSMBClearPass.checked = false;
    renderConfig(state.snapshot);
    els.configFeedback.textContent = 'Đã hủy các thay đổi chưa lưu.';
    els.configFeedback.className = 'feedback-text neutral';
  }

  async function saveConfig(ev) {
    ev.preventDefault();
    els.configFeedback.textContent = 'Đang lưu...';
    els.configFeedback.className = 'feedback-text';

    const { payload, error, errorTab } = buildConfigPayload({
      image_name: els.cfgImage.value,
      layout_mode: els.cfgLayout.value,
      c_size_gb: els.cfgCSize.value,
      allow_scale_down: els.cfgScaleDown.checked,
      max_concurrency: els.cfgConcurrency.value,
      auto_approve: els.cfgAutoApprove.disabled ? false : els.cfgAutoApprove.checked,
      sync_rtc: els.cfgSyncRTC.checked,
      assign_hostname: els.cfgAssignHost.checked,
      hostname_prefix: els.cfgHostPrefix.value,
      hostname_start_num: els.cfgHostStart.value,
      post_action: els.cfgPostAction.value,
      smb_share_url: els.cfgSMBURL ? els.cfgSMBURL.value : '',
      smb_username: els.cfgSMBUser ? els.cfgSMBUser.value : '',
      smb_password: els.cfgSMBPass ? els.cfgSMBPass.value : '',
      clear_smb_password: Boolean(els.cfgSMBClearPass && els.cfgSMBClearPass.checked),
      multicast_enabled: Boolean(els.cfgMCEnabled && els.cfgMCEnabled.checked),
      multicast_min_clients: els.cfgMCMin ? els.cfgMCMin.value : 2,
      multicast_wait_sec: els.cfgMCWait ? els.cfgMCWait.value : 30,
      multicast_port_base: els.cfgMCPort ? els.cfgMCPort.value : 9000,
      multicast_max_bitrate: els.cfgMCBitrate ? els.cfgMCBitrate.value : '',
      pi_enabled: els.cfgPiEnabled.checked,
      pi_hook: els.cfgPiHook.value,
      pi_nic_driver_pack: els.cfgPiNIC.value,
      pi_online_drivers: Boolean(els.cfgPiOnlineDrivers && els.cfgPiOnlineDrivers.checked),
      pi_driver_pack: els.cfgPiDriverPack.value,
      pi_model_rules: getEditedModelDriverRules(),
      pi_driver_tool: els.cfgPiTool.value,
      pi_scripts: getSelectedPostInstallScripts(),
      pi_winget_presets: getSelectedWingetPresets(),
      pi_winget_custom: els.cfgPiWingetCustom ? els.cfgPiWingetCustom.value : '',
      pi_online_installers: getEditedOnlineInstallers(),
      pi_builtin_tasks: getSelectedBuiltinTasks(),
      pi_reboot_after: els.cfgPiReboot.checked,
      pi_keep_staged_files: els.cfgPiKeep.checked,
    }, state.snapshot);

    if (error) {
      if (errorTab) {
        selectConfigSubtab(errorTab);
      }
      els.configFeedback.textContent = error;
      els.configFeedback.className = 'feedback-text error';
      return;
    }

    if (els.btnSaveConfig) els.btnSaveConfig.disabled = true;
    try {
      const savedConfig = await apiRequest('/api/config', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      setConfigDirty(false);
      if (els.cfgSMBPass) els.cfgSMBPass.value = '';
      if (els.cfgSMBClearPass) els.cfgSMBClearPass.checked = false;
      state.lastPostInstallKey = '';
      if (state.snapshot) {
        state.snapshot = { ...state.snapshot, config: savedConfig };
        renderConfig(state.snapshot);
      }
      const feedbackMsg = formatSaveConfigFeedback({
        requestedPostInstall: payload.post_install,
        savedConfig,
        configPersisted: Boolean(state.snapshot && state.snapshot.config_persisted),
      });
      els.configFeedback.textContent = feedbackMsg;
      logEvent(`Đã cập nhật cấu hình: ảnh=${payload.image_name || '(chưa chọn)'}, đồng thời=${payload.max_concurrency}, layout=${payload.layout_mode}`, 'ok');
    } catch (err) {
      els.configFeedback.textContent = err.message;
      els.configFeedback.className = 'feedback-text error';
      logEvent(`Lỗi lưu cấu hình: ${err.message}`, 'err');
    } finally {
      if (els.btnSaveConfig) els.btnSaveConfig.disabled = false;
    }
  }

  async function handleClientAction(clientId, action, label) {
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
      } else if (action === 'view-log') {
        await logModalCtrl.open(clientId, label || clientId);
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
      els.sseStatus.textContent = 'Trực tuyến';
      loadConsoleLogs();
    };

    es.onmessage = (ev) => {
      try {
        const snap = JSON.parse(ev.data);
        applySnapshot(snap);
      } catch (_) {
        // Ignore malformed frame
      }
    };

    es.addEventListener('console', (ev) => {
      try {
        const entry = JSON.parse(ev.data);
        handleIncomingConsoleEntry(entry);
      } catch (_) {
        // Ignore malformed console frame
      }
    });

    es.onerror = () => {
      els.sseDot.className = 'status-dot dot-warn';
      els.sseStatus.textContent = 'Đang kết nối lại...';
    };
  }

  function applyTheme(theme) {
    const t = getThemeState(theme);
    document.documentElement.classList.toggle('dark', t.isDark);
    if (els.themeIconSun) els.themeIconSun.classList.toggle('hidden', t.hideSun);
    if (els.themeIconMoon) els.themeIconMoon.classList.toggle('hidden', t.hideMoon);
    if (els.themeLabel) els.themeLabel.textContent = t.label;
    try {
      window.localStorage.setItem('lan-deploy-theme', t.isDark ? 'dark' : 'light');
    } catch (_) {}
  }

  function setMobileNav(open) {
    if (!els.studioShell || !els.mobileBackdrop) return;
    els.studioShell.classList.toggle('mobile-nav-open', open);
    els.mobileBackdrop.classList.toggle('hidden', !open);
  }

  function selectConfigSubtab(tab) {
    state.activeConfigTab = resolveConfigSubtab(tab);
    for (const btn of els.configSubtabs) {
      const isActive = btn.dataset.configTab === state.activeConfigTab;
      btn.classList.toggle('active', isActive);
      btn.setAttribute('aria-selected', isActive ? 'true' : 'false');
    }
    for (const panel of els.configTabPanels) {
      panel.classList.toggle('hidden', panel.dataset.configPanel !== state.activeConfigTab);
    }
  }

  function selectNavTab(tab) {
    state.activeTab = NAV_TITLES[tab] ? tab : 'all';
    if (els.headerViewTitle) els.headerViewTitle.textContent = NAV_TITLES[state.activeTab];

    for (const btn of els.navItems) {
      btn.classList.toggle('active', btn.dataset.nav === state.activeTab);
    }

    const visible = resolveVisibleSections(state.activeTab);
    if (els.secOverviewSummary) els.secOverviewSummary.classList.toggle('hidden', !visible.overviewSummary);
    if (els.secClients) els.secClients.classList.toggle('hidden', !visible.clients);
    if (els.secConfig) els.secConfig.classList.toggle('hidden', !visible.config);
    if (els.secPlugins) els.secPlugins.classList.toggle('hidden', !visible.plugins);
    if (els.secLogs) els.secLogs.classList.toggle('hidden', !visible.logs);
    if (els.secConsole) els.secConsole.classList.toggle('hidden', !visible.console);
    if (visible.console) {
      scrollConsoleToBottom();
    }
    syncConfigDirtyIndicators();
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

    for (const btn of els.configSubtabs) {
      btn.addEventListener('click', () => selectConfigSubtab(btn.dataset.configTab));
    }

    if (els.btnOverviewEditConfig) {
      els.btnOverviewEditConfig.addEventListener('click', () => selectNavTab('config'));
    }
    for (const cell of els.overviewJumpCells) {
      cell.addEventListener('click', () => {
        if (cell.dataset.jumpConfigTab) {
          selectConfigSubtab(cell.dataset.jumpConfigTab);
        }
        selectNavTab('config');
      });
    }

    selectConfigSubtab(state.activeConfigTab);
    selectNavTab(state.activeTab);
  }

  async function bootstrap() {
    initStudioShell();
    els.configForm.addEventListener('submit', saveConfig);
    els.configForm.addEventListener('input', () => {
      setConfigDirty(true);
      syncSMBInputs();
      els.configFeedback.textContent = '';
    });
    els.configForm.addEventListener('change', () => {
      setConfigDirty(true);
      syncLayoutInputs();
      syncHostnameInputs();
      syncSMBInputs();
      syncMulticastInputs();
      syncPostInstallInputs();
      updateImageWarning();
    });

    if (els.btnAddModelRule) {
      els.btnAddModelRule.addEventListener('click', () => {
        const drivers = (state.snapshot && state.snapshot.post_install && state.snapshot.post_install.drivers) || [];
        const currentRules = getEditedModelDriverRules();
        if (currentRules.length >= MAX_DRIVER_MODEL_RULES) {
          els.configFeedback.textContent = `Chỉ hỗ trợ tối đa ${MAX_DRIVER_MODEL_RULES} quy tắc ánh xạ model.`;
          els.configFeedback.className = 'feedback-text error';
          return;
        }
        currentRules.push({ model_pattern: '', driver_pack: '' });
        renderModelDriverRules(currentRules, drivers);
        setConfigDirty(true);
        syncPostInstallInputs();
        const inputs = els.cfgPiModelRules.querySelectorAll('.pi-rule-pattern');
        if (inputs.length > 0) inputs[inputs.length - 1].focus();
      });
    }

    els.cfgPiModelRules.addEventListener('click', (ev) => {
      const removeBtn = ev.target.closest('.pi-rule-remove');
      if (!removeBtn) return;
      const row = removeBtn.closest('.pi-rule-row');
      if (row) row.remove();
      if (els.cfgPiModelRules.querySelectorAll('.pi-rule-row').length === 0) {
        renderModelDriverRules([], []);
      }
      setConfigDirty(true);
    });

    if (els.btnAddOnlineInstaller) {
      els.btnAddOnlineInstaller.addEventListener('click', () => {
        const current = getEditedOnlineInstallers();
        if (current.length >= MAX_ONLINE_INSTALLERS) {
          els.configFeedback.textContent = `Chỉ hỗ trợ tối đa ${MAX_ONLINE_INSTALLERS} link tải trực tiếp.`;
          els.configFeedback.className = 'feedback-text error';
          return;
        }
        current.push({ name: '', url: '', silent_args: '', sha256: '' });
        renderOnlineInstallers(current);
        setConfigDirty(true);
        syncPostInstallInputs();
        const inputs = els.cfgPiOnlineInstallers.querySelectorAll('.pi-inst-name');
        if (inputs.length > 0) inputs[inputs.length - 1].focus();
      });
    }

    if (els.cfgPiOnlineInstallers) {
      els.cfgPiOnlineInstallers.addEventListener('click', (ev) => {
        const removeBtn = ev.target.closest('.pi-inst-remove');
        if (!removeBtn) return;
        const row = removeBtn.closest('.pi-installer-row');
        if (row) row.remove();
        if (els.cfgPiOnlineInstallers.querySelectorAll('.pi-installer-row').length === 0) {
          renderOnlineInstallers([]);
        }
        setConfigDirty(true);
      });
    }

    if (els.cfgPiBuiltinTasks) {
      els.cfgPiBuiltinTasks.addEventListener('click', (ev) => {
        const selectAllBtn = ev.target.closest('.pi-group-select-all');
        const clearBtn = ev.target.closest('.pi-group-clear');
        if (!selectAllBtn && !clearBtn) return;
        if (!els.cfgPiEnabled.checked) return;
        const groupEl = ev.target.closest('.pi-task-group');
        if (!groupEl) return;
        const checkState = Boolean(selectAllBtn);
        for (const cb of groupEl.querySelectorAll('input[type="checkbox"]')) {
          cb.checked = checkState;
        }
        setConfigDirty(true);
        syncUtilitiesStatus();
      });
    }

    if (els.btnDiscardConfig) {
      els.btnDiscardConfig.addEventListener('click', discardConfigChanges);
    }

    if (els.btnEnablePiFromUtilities) {
      els.btnEnablePiFromUtilities.addEventListener('click', () => {
        if (els.cfgPiEnabled) {
          els.cfgPiEnabled.checked = true;
          setConfigDirty(true);
          syncPostInstallInputs();
          els.configFeedback.textContent = '';
        }
      });
    }

    if (els.btnUtilitiesClearAll && els.cfgPiBuiltinTasks) {
      els.btnUtilitiesClearAll.addEventListener('click', () => {
        if (!els.cfgPiEnabled || !els.cfgPiEnabled.checked) return;
        for (const cb of els.cfgPiBuiltinTasks.querySelectorAll('input[type="checkbox"]')) {
          cb.checked = false;
        }
        setConfigDirty(true);
        syncUtilitiesStatus();
      });
    }

    if (els.btnSMBAutofill) {
      els.btnSMBAutofill.addEventListener('click', () => {
        const snap = state.snapshot || {};
        const resolved = resolveAutoFillSMBURL(snap.smb_detection, snap.server_ip || window.location.hostname);
        if (!resolved.url) {
          els.configFeedback.textContent = 'Không xác định được IP máy chủ để gợi ý SMB Share URL.';
          els.configFeedback.className = 'feedback-text error';
          return;
        }
        els.cfgSMBURL.value = resolved.url;
        setConfigDirty(true);
        syncSMBInputs();
        els.configFeedback.textContent = resolved.detected
          ? `Đã tự động điền SMB Share đang mở (${resolved.url}) — bấm "Lưu cấu hình" để áp dụng.`
          : `Đã điền gợi ý ${resolved.url} — hãy chạy lệnh chia sẻ thư mục images/ rồi bấm "Lưu cấu hình".`;
        els.configFeedback.className = 'feedback-text';
      });
    }

    if (els.btnSMBAutoshare) {
      els.btnSMBAutoshare.addEventListener('click', async () => {
        els.btnSMBAutoshare.disabled = true;
        const origLabel = els.btnSMBAutoshare.textContent;
        els.btnSMBAutoshare.textContent = 'Đang tạo...';
        try {
          const res = await apiRequest('/api/smb/auto-share', { method: 'POST' });
          if (els.cfgSMBURL) els.cfgSMBURL.value = res.share_url || '';
          if (els.cfgSMBUser) els.cfgSMBUser.value = res.username || '';
          if (els.cfgSMBPass) els.cfgSMBPass.value = '';
          if (els.cfgSMBClearPass) els.cfgSMBClearPass.checked = false;
          setConfigDirty(false);
          syncSMBInputs();
          await refreshSnapshot();
          els.configFeedback.textContent = `Đã tạo user riêng (${res.username}), chia sẻ images/ và lưu cấu hình SMB (${res.share_url}).`;
          els.configFeedback.className = 'feedback-text ok';
        } catch (err) {
          els.configFeedback.textContent = `Không tạo được SMB Share: ${err.message}`;
          els.configFeedback.className = 'feedback-text error';
        } finally {
          els.btnSMBAutoshare.disabled = false;
          els.btnSMBAutoshare.textContent = origLabel;
        }
      });
    }

    if (els.btnSMBCopyCmd) {
      els.btnSMBCopyCmd.addEventListener('click', async () => {
        const text = (els.smbSetupCmd && els.smbSetupCmd.textContent) || '';
        if (!text) return;
        try {
          if (navigator.clipboard && navigator.clipboard.writeText) {
            await navigator.clipboard.writeText(text);
          } else {
            const ta = document.createElement('textarea');
            ta.value = text;
            document.body.appendChild(ta);
            ta.select();
            document.execCommand('copy');
            document.body.removeChild(ta);
          }
          els.btnSMBCopyCmd.textContent = 'Đã sao chép!';
          setTimeout(() => { els.btnSMBCopyCmd.textContent = 'Sao chép lệnh'; }, 1800);
        } catch (err) {
          logEvent(`Không sao chép được lệnh SMB: ${err.message}`, 'warn');
        }
      });
    }

    if (els.btnMulticastStart) {
      els.btnMulticastStart.addEventListener('click', async () => {
        try {
          const res = await apiRequest('/api/multicast/start', { method: 'POST' });
          logEvent(`Đã kích hoạt đợt Multicast ${res.session_id || ''} cho ${res.clients || 0} máy.`, 'ok');
        } catch (err) {
          logEvent(`Không thể phát Multicast ngay: ${err.message}`, 'err');
        }
      });
    }

    if (els.btnMulticastCancel) {
      els.btnMulticastCancel.addEventListener('click', async () => {
        try {
          await apiRequest('/api/multicast/cancel', { method: 'POST' });
          logEvent('Đã gửi lệnh hủy đợt phát Multicast.', 'warn');
        } catch (err) {
          logEvent(`Lỗi hủy đợt Multicast: ${err.message}`, 'err');
        }
      });
    }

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
      handleClientAction(btn.dataset.clientId, btn.dataset.action, btn.dataset.clientLabel);
    });

    els.btnClearLog.addEventListener('click', () => {
      els.eventLog.innerHTML = '';
    });

    if (els.consoleFilterInput) {
      els.consoleFilterInput.addEventListener('input', () => {
        state.consoleFilter = els.consoleFilterInput.value || '';
        renderConsoleLogs();
      });
    }

    if (els.consoleAutoScroll) {
      els.consoleAutoScroll.addEventListener('change', () => {
        state.consoleAutoScroll = Boolean(els.consoleAutoScroll.checked);
        if (state.consoleAutoScroll) {
          scrollConsoleToBottom();
        }
      });
    }

    if (els.btnConsoleCopy) {
      els.btnConsoleCopy.addEventListener('click', async () => {
        const filtered = filterConsoleEntries(state.consoleEntries, state.consoleFilter);
        const text = formatConsoleEntriesText(filtered);
        if (!text) return;
        try {
          if (navigator.clipboard && navigator.clipboard.writeText) {
            await navigator.clipboard.writeText(text);
          } else {
            const ta = document.createElement('textarea');
            ta.value = text;
            document.body.appendChild(ta);
            ta.select();
            document.execCommand('copy');
            document.body.removeChild(ta);
          }
          els.btnConsoleCopy.textContent = 'Đã sao chép!';
          setTimeout(() => { els.btnConsoleCopy.textContent = 'Sao chép'; }, 1800);
        } catch (err) {
          logEvent(`Không sao chép được console log: ${err.message}`, 'warn');
        }
      });
    }

    if (els.btnConsoleClear) {
      els.btnConsoleClear.addEventListener('click', async () => {
        try {
          await apiRequest('/api/console/clear', { method: 'POST' });
          state.consoleEntries = [];
          renderConsoleLogs();
        } catch (err) {
          logEvent(`Không xóa được console log: ${err.message}`, 'err');
        }
      });
    }

    els.btnLogClose.addEventListener('click', () => logModalCtrl.close());
    els.btnLogRefresh.addEventListener('click', () => logModalCtrl.refresh());
    els.logModal.addEventListener('click', (ev) => {
      if (ev.target === els.logModal) {
        logModalCtrl.close();
      }
    });
    document.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape' && !els.logModal.classList.contains('hidden')) {
        logModalCtrl.close();
        return;
      }
      if ((ev.ctrlKey || ev.metaKey) && String(ev.key || '').toLowerCase() === 's' && state.activeTab === 'config') {
        ev.preventDefault();
        if (typeof els.configForm.requestSubmit === 'function') {
          els.configForm.requestSubmit();
        } else {
          els.configForm.dispatchEvent(new Event('submit', { cancelable: true, bubbles: true }));
        }
      }
    });

    try {
      const snap = await apiRequest('/api/snapshot');
      applySnapshot(snap);
      logEvent('Đã kết nối máy chủ LAN Deploy.', 'ok');
      if (snap.config_restored) {
        logEvent('Đã khôi phục cấu hình bung ảnh từ config.json.', 'info');
      }
    } catch (err) {
      logEvent(`Không thể tải trạng thái ban đầu: ${err.message}`, 'err');
    }

    loadConsoleLogs();
    connectSSE();
  }

  bootstrap();
})();
