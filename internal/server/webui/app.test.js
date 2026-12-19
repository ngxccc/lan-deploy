'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const app = require('./app.js');

test('escapeHTML escapes XSS-sensitive characters and nullish values', () => {
  assert.equal(
    app.escapeHTML(`<img src="x" onerror='alert(1)'> & "test"`),
    '&lt;img src=&quot;x&quot; onerror=&#39;alert(1)&#39;&gt; &amp; &quot;test&quot;'
  );
  assert.equal(app.escapeHTML(null), '');
  assert.equal(app.escapeHTML(undefined), '');
  assert.equal(app.escapeHTML(42), '42');
});

test('formatBytes and formatRAM format capacities consistently', () => {
  assert.equal(app.formatBytes(0), '0 B');
  assert.equal(app.formatBytes(-5), '0 B');
  assert.equal(app.formatBytes(512), '512 B');
  assert.equal(app.formatBytes(1500), '1.5 KB');
  assert.equal(app.formatBytes(120_000_000_000), '120 GB');
  assert.equal(app.formatRAM(0), '--');
  assert.equal(app.formatRAM(8 * 1024 * 1024 * 1024), '8.0 GB RAM');
});

test('buildImageWarning gives engine-specific guidance without hardcoding terabyte', () => {
  assert.match(app.buildImageWarning([], ''), /images\//);

  const images = [
    { name: 'win11.tbi', engine: 'terabyte', engine_ready: false },
    { name: 'lab.img.zst', engine: 'partclone', engine_ready: false },
    { name: 'corp.wim', engine: 'wimlib', engine_ready: false },
    { name: 'ready.wim', engine: 'wimlib', engine_ready: true },
  ];

  assert.equal(app.buildImageWarning(images, 'ready.wim'), '');

  const tbiWarn = app.buildImageWarning(images, 'win11.tbi');
  assert.match(tbiWarn, /plugins\/terabyte\/imagel/);

  const partcloneWarn = app.buildImageWarning(images, 'lab.img.zst');
  assert.match(partcloneWarn, /partclone/);
  assert.doesNotMatch(partcloneWarn, /plugins\/terabyte\/imagel/);

  const wimWarn = app.buildImageWarning(images, 'corp.wim');
  assert.match(wimWarn, /wimlib-imagex/);
  assert.doesNotMatch(wimWarn, /plugins\/terabyte\/imagel/);
});

test('computeClientStats counts client lifecycle states and formats active slot ratio', () => {
  const clients = [
    { state: 'pending_approval' },
    { state: 'pending_approval' },
    { state: 'queued' },
    { state: 'deploying' },
    { state: 'post_deploy' },
    { state: 'post_install' },
    { state: 'completed' },
    { state: 'failed' },
    { state: 'rejected' },
  ];

  const stats = app.computeClientStats(clients, 4);
  assert.deepEqual(stats, {
    total: 9,
    pending: 2,
    queued: 1,
    active: 2,
    postInstall: 1,
    completed: 1,
    activeDisplay: '2 / 4',
  });
});

test('shouldShowConfigNavDot shows dirty dot whenever user is away from config tab (including overview)', () => {
  assert.equal(app.shouldShowConfigNavDot(false, 'clients'), false);
  assert.equal(app.shouldShowConfigNavDot(false, 'all'), false);
  assert.equal(app.shouldShowConfigNavDot(true, 'config'), false);
  assert.equal(app.shouldShowConfigNavDot(true, 'all'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'clients'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'plugins'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'logs'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'console'), true);
});

test('getThemeState aligns visible icon with active theme label', () => {
  assert.deepEqual(app.getThemeState('dark'), {
    isDark: true,
    hideSun: true,
    hideMoon: false,
    label: 'Giao diện: Tối',
  });
  assert.deepEqual(app.getThemeState('light'), {
    isDark: false,
    hideSun: false,
    hideMoon: true,
    label: 'Giao diện: Sáng',
  });
});

test('normalizeModelDriverRules trims, preserves order, and rejects invalid or duplicate rules', () => {
  const ok = app.normalizeModelDriverRules([
    { model_pattern: '  ', driver_pack: '' },
    { model_pattern: '  HP Compaq 6000 Pro  ', driver_pack: 'hp-6000' },
    { model_pattern: 'OptiPlex 7010', driver_pack: 'dell-7010.zip' },
  ]);
  assert.equal(ok.error, '');
  assert.deepEqual(ok.rules, [
    { model_pattern: 'HP Compaq 6000 Pro', driver_pack: 'hp-6000' },
    { model_pattern: 'OptiPlex 7010', driver_pack: 'dell-7010.zip' },
  ]);

  const missingPack = app.normalizeModelDriverRules([{ model_pattern: 'HP 6000', driver_pack: '' }]);
  assert.notEqual(missingPack.error, '');

  const dupCI = app.normalizeModelDriverRules([
    { model_pattern: 'HP 6000', driver_pack: 'a' },
    { model_pattern: 'hp 6000', driver_pack: 'b' },
  ]);
  assert.match(dupCI.error, /Trùng mẫu model/);

  const ctrl = app.normalizeModelDriverRules([{ model_pattern: 'HP\n6000', driver_pack: 'a' }]);
  assert.match(ctrl.error, /ký tự điều khiển/);

  const tooLong = app.normalizeModelDriverRules([{ model_pattern: 'x'.repeat(129), driver_pack: 'a' }]);
  assert.match(tooLong.error, /128 byte/);

  const tooMany = Array.from({ length: 65 }, (_, i) => ({
    model_pattern: `Model-${i}`,
    driver_pack: 'pack',
  }));
  assert.match(app.normalizeModelDriverRules(tooMany).error, /64/);
});

test('buildConfigPayload enforces ProxyDHCP auto_approve lock and preserves script order & model rules', () => {
  const form = {
    image_name: 'win10.wim',
    layout_mode: 'split_cd',
    c_size_gb: '120',
    allow_scale_down: true,
    max_concurrency: '6',
    auto_approve: true,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'LAB-',
    hostname_start_num: '10',
    post_action: 'reboot',
    pi_enabled: true,
    pi_hook: 'runonce',
    pi_nic_driver_pack: 'nic.zip',
    pi_driver_pack: 'default-pack',
    pi_model_rules: [
      { model_pattern: 'HP ProDesk 400', driver_pack: 'hp-400' },
    ],
    pi_driver_tool: 'sdio',
    pi_scripts: ['01-office.ps1', '02-tweak.cmd'],
    pi_reboot_after: true,
    pi_keep_staged_files: false,
  };

  const proxySnap = {
    dhcp_mode: 'proxy',
    images: [{ name: 'win10.wim', engine: 'wimlib', engine_ready: true }],
    config: { tbi_image_part_id: '0x2', smb_share_url: '//srv/share' },
  };
  const proxyRes = app.buildConfigPayload(form, proxySnap);
  assert.equal(proxyRes.error, '');
  assert.equal(proxyRes.payload.auto_approve, false);
  assert.equal(proxyRes.payload.engine, 'wimlib');
  assert.equal(proxyRes.payload.tbi_image_part_id, '0x2');
  assert.equal(proxyRes.payload.smb_share_url, '//srv/share');
  assert.deepEqual(proxyRes.payload.post_install.scripts, ['01-office.ps1', '02-tweak.cmd']);
  assert.deepEqual(proxyRes.payload.post_install.driver_model_rules, [
    { model_pattern: 'HP ProDesk 400', driver_pack: 'hp-400' },
  ]);

  const standaloneRes = app.buildConfigPayload(form, { ...proxySnap, dhcp_mode: 'standalone' });
  assert.equal(standaloneRes.error, '');
  assert.equal(standaloneRes.payload.auto_approve, true);
});

test('createLogModalController guards against out-of-order responses and reports truncation', async () => {
  const renders = [];
  const deferred = new Map();

  const ctrl = app.createLogModalController({
    fetchLog: (clientId) => new Promise((resolve, reject) => {
      deferred.set(clientId, { resolve, reject });
    }),
    onRender: (view) => renders.push(view),
  });

  const pA = ctrl.open('client-a', 'PC-01');
  const pB = ctrl.open('client-b', 'PC-02');

  deferred.get('client-b').resolve({
    client_id: 'client-b',
    log: 'PC-02 <script>alert(1)</script> ok',
    size_bytes: 65536,
    truncated: true,
    updated_at: '2026-12-16T10:00:00Z',
  });
  assert.equal(await pB, true);

  // Late response from client-a must be ignored so client-b log stays visible.
  deferred.get('client-a').resolve({
    client_id: 'client-a',
    log: 'STALE PC-01 LOG',
    size_bytes: 128,
    truncated: false,
  });
  assert.equal(await pA, false);

  const last = renders[renders.length - 1];
  assert.equal(last.open, true);
  assert.match(last.title, /PC-02/);
  assert.equal(last.bodyText, 'PC-02 <script>alert(1)</script> ok');
  assert.match(last.noticeText, /64 KB/);

  ctrl.close();
  assert.equal(renders[renders.length - 1].open, false);
  assert.equal(ctrl.getActiveClientId(), '');
});

test('HTML, CSS, and JS keep deduplication and safe DOM invariants', () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, 'style.css'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  // Removed duplicate elements must stay removed
  assert.doesNotMatch(html, /id="slots-counter"/);
  assert.doesNotMatch(html, /id="header-view-desc"/);
  assert.doesNotMatch(html, /id="postinstall-summary"/);

  // Removed unused CSS rules must stay removed
  assert.doesNotMatch(css, /\.metric-pill\b/);
  assert.doesNotMatch(css, /\.header-desc\b/);
  assert.doesNotMatch(css, /\.sidebar-collapsed\s+\.brand-text\b/);

  // Required new elements and safe rendering
  assert.match(html, /data-kpi="active"/);
  assert.match(html, /id="dmi-models-datalist"/);
  assert.match(html, /id="cfg-pi-model-rules"/);
  assert.match(html, /id="log-modal"/);
  assert.match(html, /id="log-modal-body"/);
  assert.match(js, /els\.logModalBody\.textContent\s*=/);
  assert.doesNotMatch(js, /els\.logModalBody\.innerHTML/);
});

test('buildConfigPayload allows empty enabled post_install and formatSaveConfigFeedback reports auto-disable', () => {
  const res = app.buildConfigPayload({
    image_name: 'win10.wim',
    layout_mode: 'split_cd',
    c_size_gb: '100',
    allow_scale_down: true,
    max_concurrency: '4',
    auto_approve: false,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'PC-',
    hostname_start_num: '1',
    post_action: 'reboot',
    pi_enabled: true,
    pi_hook: 'runonce',
    pi_nic_driver_pack: '',
    pi_driver_pack: '',
    pi_model_rules: [],
    pi_driver_tool: '',
    pi_scripts: [],
    pi_reboot_after: true,
    pi_keep_staged_files: false,
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win10.wim', engine: 'wimlib', engine_ready: true }],
    config: {},
  });

  assert.equal(res.error, '');
  assert.equal(res.payload.post_install.enabled, true);
  assert.equal(app.hasPostInstallItems(res.payload.post_install), false);

  const feedback = app.formatSaveConfigFeedback({
    requestedPostInstall: res.payload.post_install,
    savedConfig: { post_install: { enabled: false } },
    configPersisted: true,
  });
  assert.equal(
    feedback,
    'Đã lưu cấu hình (tự động tắt Post-Install vì chưa chọn driver, công cụ, tác vụ, script hoặc quy tắc model nào).'
  );

  const normalFeedback = app.formatSaveConfigFeedback({
    requestedPostInstall: { enabled: true, driver_pack: 'AllDrivers' },
    savedConfig: { post_install: { enabled: true } },
    configPersisted: true,
  });
  assert.equal(normalFeedback, 'Đã lưu cấu hình vào config.json!');
});

test('resolveAutoFillSMBURL prefers detected share and falls back to suggested URL', () => {
  assert.deepEqual(
    app.resolveAutoFillSMBURL({ detected_url: '//172.168.2.207/LanDeploy/images', share_name: 'LanDeploy', suggested_url: '//172.168.2.207/images' }, '172.168.2.207'),
    { url: '//172.168.2.207/LanDeploy/images', detected: true, shareName: 'LanDeploy' }
  );
  assert.deepEqual(
    app.resolveAutoFillSMBURL({ suggested_url: '//172.168.2.207/images' }, '172.168.2.207'),
    { url: '//172.168.2.207/images', detected: false, shareName: '' }
  );
  assert.deepEqual(
    app.resolveAutoFillSMBURL({}, '172.168.2.207'),
    { url: '//172.168.2.207/images', detected: false, shareName: '' }
  );
});

test('formatMulticastBanner reflects waiting, active, and unavailable native multicast states', () => {
  const hidden = app.formatMulticastBanner({ multicast_enabled: false }, { active: false });
  assert.equal(hidden.visible, false);

  const waiting = app.formatMulticastBanner(
    { multicast_enabled: true, multicast_min_clients: 3 },
    { available: true, active: false, waiting_clients: 2 }
  );
  assert.equal(waiting.visible, true);
  assert.equal(waiting.canStart, true);
  assert.equal(waiting.canCancel, false);
  assert.match(waiting.text, /2\/3/);

  const active = app.formatMulticastBanner(
    { multicast_enabled: true },
    { available: true, active: true, session_id: 'wave-1', image_name: 'lab.img.zst', port_base: 9000, active_clients: 5, waiting_clients: 1 }
  );
  assert.equal(active.visible, true);
  assert.equal(active.canStart, false);
  assert.equal(active.canCancel, true);
  assert.match(active.text, /wave-1/);
  assert.match(active.text, /5 máy/);
});

test('buildConfigPayload handles SMB auth/clear flags, Multicast fields, and new DOM controls exist', () => {
  const res = app.buildConfigPayload({
    image_name: 'win11.esd',
    layout_mode: 'split_cd',
    c_size_gb: '100',
    allow_scale_down: true,
    max_concurrency: '4',
    auto_approve: false,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'PC-',
    hostname_start_num: '1',
    post_action: 'reboot',
    smb_share_url: '  //172.168.2.207/images  ',
    smb_username: 'LAB\\deploy',
    smb_password: '',
    clear_smb_password: true,
    multicast_enabled: true,
    multicast_min_clients: '5',
    multicast_wait_sec: '45',
    multicast_port_base: '9002',
    multicast_max_bitrate: '800m',
    pi_enabled: false,
    pi_hook: 'runonce',
    pi_nic_driver_pack: '',
    pi_driver_pack: '',
    pi_model_rules: [],
    pi_driver_tool: '',
    pi_scripts: [],
    pi_reboot_after: false,
    pi_keep_staged_files: false,
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.esd', engine: 'wimlib', engine_ready: true }],
    config: {},
  });

  assert.equal(res.error, '');
  assert.equal(res.payload.engine, 'wimlib');
  assert.equal(res.payload.smb_share_url, '//172.168.2.207/images');
  assert.equal(res.payload.smb_username, 'LAB\\deploy');
  assert.equal(res.payload.clear_smb_password, true);
  assert.equal(res.payload.multicast_enabled, true);
  assert.equal(res.payload.multicast_min_clients, 5);
  assert.equal(res.payload.multicast_wait_sec, 45);
  assert.equal(res.payload.multicast_port_base, 9002);
  assert.equal(res.payload.multicast_max_bitrate, '800m');

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="cfg-smb-url"/);
  assert.match(html, /id="btn-smb-autofill"/);
  assert.match(html, /id="cfg-smb-user"/);
  assert.match(html, /id="cfg-smb-pass"/);
  assert.match(html, /id="cfg-mc-enabled"/);
  assert.match(html, /id="multicast-banner"/);
  assert.match(html, /id="btn-multicast-start"/);
  assert.match(html, /id="btn-multicast-cancel"/);
});

test('formatWindowsRunnerBadge and builtin_tasks payload/DOM integration work cleanly', () => {
  const ready = app.formatWindowsRunnerBadge({ available: true, size_bytes: 5_400_000 });
  assert.equal(ready.available, true);
  assert.match(ready.badgeText, /lan-deploy\.exe sẵn sàng/);
  assert.match(ready.badgeText, /5\.4 MB/);
  assert.equal(ready.warningText, '');

  const missing = app.formatWindowsRunnerBadge({ available: false });
  assert.equal(missing.available, false);
  assert.match(missing.badgeText, /Thiếu lan-deploy\.exe/);
  assert.match(missing.warningText, /build-all\.sh/);

  assert.equal(app.hasPostInstallItems({ builtin_tasks: ['disable_fast_startup'] }), true);

  const res = app.buildConfigPayload({
    image_name: 'win11.wim',
    layout_mode: 'split_cd',
    c_size_gb: '100',
    allow_scale_down: true,
    max_concurrency: '4',
    auto_approve: false,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'PC-',
    hostname_start_num: '1',
    post_action: 'reboot',
    pi_enabled: true,
    pi_hook: 'runonce',
    pi_scripts: ['01-7zip.msi'],
    pi_builtin_tasks: ['power_lab_no_sleep', 'disable_fast_startup'],
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.wim', engine: 'wimlib', engine_ready: true }],
    config: {},
  });
  assert.equal(res.error, '');
  assert.deepEqual(res.payload.post_install.scripts, ['01-7zip.msi']);
  assert.deepEqual(res.payload.post_install.builtin_tasks, ['power_lab_no_sleep', 'disable_fast_startup']);

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="pi-runner-badge"/);
  assert.match(html, /id="pi-runner-warn"/);
  assert.match(html, /id="cfg-pi-builtin-tasks"/);
});

test('parseWingetPackages, normalizeOnlineInstallers, and Wave 4 Web UI integration work cleanly', () => {
  const wg = app.parseWingetPackages(['Google.Chrome', '7zip.7zip'], 'google.chrome, Mozilla.Firefox; Notepad++.Notepad++');
  assert.equal(wg.error, '');
  assert.deepEqual(wg.packages, ['Google.Chrome', '7zip.7zip', 'Mozilla.Firefox', 'Notepad++.Notepad++']);

  assert.notEqual(app.parseWingetPackages([], 'no-dot-id').error, '');
  assert.notEqual(app.parseWingetPackages([], 'Bad;Cmd.Pkg').error, '');

  const sha = 'a'.repeat(64);
  const inst = app.normalizeOnlineInstallers([
    { name: '', url: '', silent_args: '', sha256: '' },
    { name: '7zip.msi', url: 'https://example.com/7z.msi', silent_args: '', sha256: sha.toUpperCase() },
    { name: 'CustomApp', url: 'https://example.com/setup.exe', silent_args: '/S', sha256: '' },
  ]);
  assert.equal(inst.error, '');
  assert.deepEqual(inst.installers, [
    { name: '7zip.msi', url: 'https://example.com/7z.msi', sha256: sha },
    { name: 'CustomApp', url: 'https://example.com/setup.exe', silent_args: '/S' },
  ]);

  assert.notEqual(app.normalizeOnlineInstallers([{ name: 'bad', url: 'ftp://x/a.exe' }]).error, '');
  assert.notEqual(app.normalizeOnlineInstallers([{ name: 'bad', url: 'https://x/a.exe', sha256: '1234' }]).error, '');

  assert.equal(app.hasPostInstallItems({ online_drivers: true }), true);
  assert.equal(app.hasPostInstallItems({ winget_packages: ['Google.Chrome'] }), true);
  assert.equal(app.hasPostInstallItems({ online_installers: [{ name: 'a.msi', url: 'https://x/a.msi' }] }), true);

  const res = app.buildConfigPayload({
    image_name: 'win11.wim',
    layout_mode: 'split_cd',
    c_size_gb: '100',
    allow_scale_down: true,
    max_concurrency: '4',
    auto_approve: false,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'PC-',
    hostname_start_num: '1',
    post_action: 'reboot',
    pi_enabled: true,
    pi_hook: 'runonce',
    pi_online_drivers: true,
    pi_winget_presets: ['Google.Chrome'],
    pi_winget_custom: 'Python.Python.3.12',
    pi_online_installers: [{ name: '7zip.msi', url: 'https://example.com/7z.msi' }],
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.wim', engine: 'wimlib', engine_ready: true }],
    config: {},
  });
  assert.equal(res.error, '');
  assert.equal(res.payload.post_install.online_drivers, true);
  assert.deepEqual(res.payload.post_install.winget_packages, ['Google.Chrome', 'Python.Python.3.12']);
  assert.deepEqual(res.payload.post_install.online_installers, [{ name: '7zip.msi', url: 'https://example.com/7z.msi' }]);

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="cfg-pi-online-drivers"/);
  assert.match(html, /id="cfg-pi-winget-presets"/);
  assert.match(html, /id="cfg-pi-winget-custom"/);
  assert.match(html, /id="cfg-pi-online-installers"/);
  assert.match(html, /id="btn-add-online-installer"/);
});

test('groupBuiltinTasks categorizes 4 Windows utility groups and preserves selective checkbox subset', () => {
  const groups = app.groupBuiltinTasks([
    { id: 'power_lab_no_sleep', title: 'No Sleep', category: 'system' },
    { id: 'enable_long_paths', title: 'Long Paths', category: 'system' },
    { id: 'explorer_show_file_ext', title: 'Show ext', category: 'explorer' },
    { id: 'explorer_disable_group_by_date', title: 'No group by date', category: 'explorer' },
    { id: 'taskbar_align_left', title: 'Taskbar Left', category: 'ui_input' },
    { id: 'enable_dark_mode', title: 'Dark Mode', category: 'ui_input' },
    { id: 'disable_start_web_search', title: 'No Bing', category: 'privacy' },
  ]);
  assert.equal(groups.length, 4);
  assert.deepEqual(groups.map((g) => g.key), ['system', 'explorer', 'ui_input', 'privacy']);
  assert.deepEqual(groups[0].tasks.map((t) => t.id), ['power_lab_no_sleep', 'enable_long_paths']);
  assert.deepEqual(groups[1].tasks.map((t) => t.id), ['explorer_show_file_ext', 'explorer_disable_group_by_date']);
  assert.deepEqual(groups[2].tasks.map((t) => t.id), ['taskbar_align_left', 'enable_dark_mode']);
  assert.deepEqual(groups[3].tasks.map((t) => t.id), ['disable_start_web_search']);

  const res = app.buildConfigPayload({
    image_name: 'win11.wim',
    layout_mode: 'split_cd',
    c_size_gb: '100',
    allow_scale_down: true,
    max_concurrency: '4',
    auto_approve: false,
    sync_rtc: true,
    assign_hostname: true,
    hostname_prefix: 'PC-',
    hostname_start_num: '1',
    post_action: 'reboot',
    pi_enabled: true,
    pi_hook: 'runonce',
    pi_builtin_tasks: ['explorer_show_file_ext', 'explorer_disable_group_by_date'],
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.wim', engine: 'wimlib', engine_ready: true }],
    config: {},
  });
  assert.equal(res.error, '');
  assert.deepEqual(res.payload.post_install.builtin_tasks, ['explorer_show_file_ext', 'explorer_disable_group_by_date']);
});

test('resolveVisibleSections prevents Overview from duplicating Config or Plugins and resolves subtabs cleanly', () => {
  assert.deepEqual(app.resolveVisibleSections('all'), {
    overviewSummary: true,
    clients: true,
    winagents: false,
    config: false,
    plugins: false,
    logs: true,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('config'), {
    overviewSummary: false,
    clients: false,
    winagents: false,
    config: true,
    plugins: false,
    logs: false,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('plugins'), {
    overviewSummary: false,
    clients: false,
    winagents: false,
    config: false,
    plugins: true,
    logs: false,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('clients'), {
    overviewSummary: false,
    clients: true,
    winagents: false,
    config: false,
    plugins: false,
    logs: false,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('winagents'), {
    overviewSummary: false,
    clients: false,
    winagents: true,
    config: false,
    plugins: false,
    logs: false,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('logs'), {
    overviewSummary: false,
    clients: false,
    winagents: false,
    config: false,
    plugins: false,
    logs: true,
    console: false,
  });
  assert.deepEqual(app.resolveVisibleSections('console'), {
    overviewSummary: false,
    clients: false,
    winagents: false,
    config: false,
    plugins: false,
    logs: false,
    console: true,
  });
  assert.deepEqual(app.resolveVisibleSections('unknown'), app.resolveVisibleSections('all'));

  assert.equal(app.resolveConfigSubtab('general'), 'general');
  assert.equal(app.resolveConfigSubtab('network'), 'network');
  assert.equal(app.resolveConfigSubtab('postinstall'), 'postinstall');
  assert.equal(app.resolveConfigSubtab('utilities'), 'utilities');
  assert.equal(app.resolveConfigSubtab('invalid'), 'general');
});

test('summarizeActiveConfig formats concise overview summary across HTTP, SMB, Multicast, and Post-Install states', () => {
  const summary = app.summarizeActiveConfig({
    images: [{ name: 'win11.wim', size_bytes: 5_200_000_000, engine: 'wimlib', engine_ready: true }],
    windows_runner: { available: true },
    config: {
      image_name: 'win11.wim',
      layout_mode: 'split_cd',
      c_size_gb: 120,
      max_concurrency: 6,
      post_action: 'reboot',
      assign_hostname: true,
      hostname_prefix: 'LAB-',
      hostname_start_num: 1,
      smb_share_url: '//10.0.0.5/images',
      post_install: {
        enabled: true,
        online_drivers: true,
        winget_packages: ['Google.Chrome', '7zip.7zip'],
        builtin_tasks: ['explorer_show_file_ext', 'explorer_disable_group_by_date', 'enable_dark_mode'],
      },
    },
  });

  assert.equal(summary.image.value, 'win11.wim');
  assert.equal(summary.image.tone, 'ok');
  assert.match(summary.image.meta, /wimlib/);
  assert.equal(summary.deploy.value, 'Chia C: 120 GB + D:');
  assert.match(summary.deploy.meta, /6 máy • Reboot • LAB-1\+/);
  assert.equal(summary.transfer.value, 'SMB trực tiếp');
  assert.equal(summary.transfer.meta, '//10.0.0.5/images');
  assert.equal(summary.postInstall.value, 'Đang bật');
  assert.equal(summary.postInstall.tone, 'ok');
  assert.match(summary.postInstall.meta, /Driver online/);
  assert.match(summary.postInstall.meta, /2 Winget/);
  assert.match(summary.postInstall.meta, /3 tiện ích/);

  const mcWarn = app.summarizeActiveConfig({
    images: [{ name: 'win10.tbi', size_bytes: 4_000_000_000, engine: 'terabyte', engine_ready: false }],
    multicast: { available: false },
    config: {
      image_name: 'win10.tbi',
      layout_mode: 'full_c',
      multicast_enabled: true,
      post_install: { enabled: false },
    },
  });
  assert.equal(mcWarn.image.tone, 'danger');
  assert.equal(mcWarn.deploy.value, 'Gộp Full C:');
  assert.equal(mcWarn.transfer.value, 'Multicast (Native Go)');
  assert.equal(mcWarn.transfer.tone, 'warn');
  assert.equal(mcWarn.postInstall.value, 'Đang tắt');
});

test('Overview summary, Config sub-tabs, and sticky Save/Discard bar invariants hold in HTML and CSS', () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, 'style.css'), 'utf8');

  // Legacy dual-column workspace-grid wrapper removed
  assert.doesNotMatch(html, /class="workspace-grid"/);
  assert.doesNotMatch(css, /\.workspace-grid\b/);

  // New Overview summary & Config ergonomics elements
  assert.match(html, /id="overview-config-summary"/);
  assert.match(html, /id="btn-overview-edit-config"/);
  assert.match(html, /id="config-subtabs"/);
  assert.match(html, /data-config-tab="general"/);
  assert.match(html, /data-config-tab="network"/);
  assert.match(html, /data-config-tab="postinstall"/);
  assert.match(html, /data-config-tab="utilities"/);
  assert.match(html, /id="pi-utilities-enable-banner"/);
  assert.match(html, /id="config-action-bar"/);
  assert.match(html, /id="btn-discard-config"/);
  assert.match(html, /id="btn-save-config"/);
  assert.match(css, /\.config-action-bar[\s\S]*position:\s*sticky/);

  // Validation errors report target subtab
  const errRes = app.buildConfigPayload({
    image_name: 'win11.wim',
    pi_enabled: true,
    pi_winget_custom: 'invalid-no-dot',
  }, {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.wim', engine: 'wimlib', engine_ready: true }],
    config: {},
  });
  assert.notEqual(errRes.error, '');
  assert.equal(errRes.errorTab, 'postinstall');
});

test('Console Server tab helpers deduplicate, bound, filter, format, and render safely via textContent', () => {
  let entries = [];
  entries = app.appendConsoleEntry(entries, { seq: 1, timestamp: '10:00:01', level: 'ok', message: '[Firewall] Đã mở cổng' }, 3);
  entries = app.appendConsoleEntry(entries, { seq: 1, timestamp: '10:00:01', level: 'ok', message: 'duplicate' }, 3);
  entries = app.appendConsoleEntry(entries, { seq: 2, timestamp: '10:00:02', level: 'warn', message: '[Cảnh báo] Thiếu plugin imagel' }, 3);
  entries = app.appendConsoleEntry(entries, { seq: 3, timestamp: '10:00:03', level: 'err', message: '[PXE] Lỗi bind UDP 67' }, 3);
  entries = app.appendConsoleEntry(entries, { seq: 4, timestamp: '10:00:04', level: 'info', message: '[Tray] Sẵn sàng' }, 3);

  assert.equal(entries.length, 3);
  assert.deepEqual(entries.map((e) => e.seq), [2, 3, 4]);

  const pxeOnly = app.filterConsoleEntries(entries, 'pxe');
  assert.equal(pxeOnly.length, 1);
  assert.equal(pxeOnly[0].seq, 3);

  assert.equal(
    app.formatConsoleEntriesText(pxeOnly),
    '[10:00:03] [PXE] Lỗi bind UDP 67'
  );

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, 'style.css'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  assert.match(html, /data-nav="console"/);
  assert.match(html, /id="section-console"/);
  assert.match(html, /id="console-line-count"/);
  assert.match(html, /id="console-filter-input"/);
  assert.match(html, /id="console-autoscroll"/);
  assert.match(html, /id="btn-console-copy"/);
  assert.match(html, /id="btn-console-clear"/);
  assert.match(html, /id="console-log-view"/);
  assert.match(css, /\.console-log-view\b/);
  assert.doesNotMatch(js, /consoleLogView\.innerHTML/);
  assert.match(js, /es\.addEventListener\('console'/);
});

test('usableDiskBytes and usableDiskGiB match Go firmware overhead math', () => {
  const gib = 1024 * 1024 * 1024;
  const mib = 1024 * 1024;
  const disk256 = 256_000_000_000;

  assert.equal(app.usableDiskBytes(disk256, 'uefi'), disk256 - 218 * mib);
  assert.equal(app.usableDiskBytes(disk256, 'legacy'), disk256 - 2 * mib);
  assert.equal(app.usableDiskBytes(100 * mib, 'uefi'), 0);

  // 256 GB decimal ~= 238.4 GiB raw -> minus 218 MiB (~0.21 GiB) => 238.2 GiB
  assert.equal(app.usableDiskGiB(disk256, 'uefi'), 238.2);
  assert.equal(app.usableDiskGiB(100 * gib, 'legacy'), 100.0);
});

test('normalizeCustomPartitions enforces 1..4 rows, label limits, and last-row-only FillRemaining', () => {
  const ok = app.normalizeCustomPartitions([
    { label: '  ', size_gb: 100, fill_remaining: false },
    { label: 'Apps', size_gb: 60, fill_remaining: false },
    { label: 'Data', size_gb: 999, fill_remaining: true },
  ]);
  assert.equal(ok.error, '');
  assert.equal(ok.fixedGB, 160);
  assert.equal(ok.hasFill, true);
  assert.deepEqual(ok.partitions, [
    { label: 'Windows', size_gb: 100, fill_remaining: false },
    { label: 'Apps', size_gb: 60, fill_remaining: false },
    { label: 'Data', size_gb: 0, fill_remaining: true },
  ]);

  assert.match(app.normalizeCustomPartitions([]).error, /ít nhất 1/);
  assert.match(
    app.normalizeCustomPartitions([
      { size_gb: 50 }, { size_gb: 50 }, { size_gb: 50 }, { size_gb: 50 }, { size_gb: 50 },
    ]).error,
    /tối đa 4/
  );
  assert.match(
    app.normalizeCustomPartitions([
      { label: 'Windows', fill_remaining: true },
      { label: 'Data', size_gb: 50 },
    ]).error,
    /cuối cùng/
  );
  assert.match(
    app.normalizeCustomPartitions([{ label: 'Win', size_gb: 0 }]).error,
    /1 GiB/
  );
  assert.match(
    app.normalizeCustomPartitions([{ label: 'x'.repeat(33), size_gb: 50 }]).error,
    /32 ký tự/
  );
});

test('assessClientDiskCapacity hard-blocks overflow, USB without confirm, and allows valid custom layouts', () => {
  const gib = 1024 * 1024 * 1024;
  const ssd240 = { path: '/dev/nvme0n1', size_bytes: 240 * gib, transport: 'nvme', media_type: 'ssd', removable: false };
  const usb64 = { path: '/dev/sdb', size_bytes: 64 * gib, transport: 'usb', media_type: 'ssd', removable: true };

  // Valid 3-partition custom layout on 240 GiB UEFI SSD
  const ok = app.assessClientDiskCapacity({
    disk: ssd240,
    firmware: 'uefi',
    layout: {
      layout_mode: 'custom',
      custom_partitions: [
        { label: 'Windows', size_gb: 100, fill_remaining: false },
        { label: 'Apps', size_gb: 60, fill_remaining: false },
        { label: 'Data', size_gb: 0, fill_remaining: true },
      ],
    },
    allowScaleDown: true,
    allowRemovableDisk: false,
    imageSizeBytes: 8 * gib,
  });
  assert.equal(ok.blocked, false);
  assert.equal(ok.segments.length, 3);
  assert.equal(ok.segments[0].letter, 'C');
  assert.equal(ok.segments[1].letter, 'D');
  assert.equal(ok.segments[2].letter, 'E');
  assert.ok(ok.segments[2].sizeGiB >= 79 && ok.segments[2].sizeGiB <= 80);

  // Hard block when fixed + 1 GiB fill exceeds usable GiB
  const over = app.assessClientDiskCapacity({
    disk: ssd240,
    firmware: 'uefi',
    layout: {
      layout_mode: 'custom',
      custom_partitions: [
        { label: 'Windows', size_gb: 150, fill_remaining: false },
        { label: 'Apps', size_gb: 100, fill_remaining: false },
        { label: 'Data', size_gb: 0, fill_remaining: true },
      ],
    },
    allowScaleDown: true,
    allowRemovableDisk: false,
    imageSizeBytes: 8 * gib,
  });
  assert.equal(over.blocked, true);
  assert.ok(over.shortfallGiB > 10);
  assert.match(over.blockingError, /thiếu/);

  // USB locked until allowRemovableDisk is checked
  const usbBlocked = app.assessClientDiskCapacity({
    disk: usb64,
    firmware: 'uefi',
    layout: { layout_mode: 'full_c' },
    allowScaleDown: true,
    allowRemovableDisk: false,
    imageSizeBytes: 5 * gib,
  });
  assert.equal(usbBlocked.blocked, true);
  assert.equal(usbBlocked.needsRemovableConfirm, true);

  const usbUnlocked = app.assessClientDiskCapacity({
    disk: usb64,
    firmware: 'uefi',
    layout: { layout_mode: 'full_c' },
    allowScaleDown: true,
    allowRemovableDisk: true,
    imageSizeBytes: 5 * gib,
  });
  assert.equal(usbUnlocked.blocked, false);
});

test('buildConfigPayload and summarizeActiveConfig support custom partitions and report general tab errors', () => {
  const snap = {
    dhcp_mode: 'proxy',
    images: [{ name: 'win11.wim', size_bytes: 5_000_000_000, engine: 'wimlib', engine_ready: true }],
    config: {},
  };

  const good = app.buildConfigPayload({
    image_name: 'win11.wim',
    layout_mode: 'custom',
    custom_partitions: [
      { label: 'Windows', size_gb: 100, fill_remaining: false },
      { label: 'Data', size_gb: 0, fill_remaining: true },
    ],
  }, snap);
  assert.equal(good.error, '');
  assert.equal(good.payload.layout_mode, 'custom');
  assert.equal(good.payload.custom_partitions.length, 2);

  const bad = app.buildConfigPayload({
    image_name: 'win11.wim',
    layout_mode: 'custom',
    custom_partitions: [],
  }, snap);
  assert.notEqual(bad.error, '');
  assert.equal(bad.errorTab, 'general');

  const summary = app.summarizeActiveConfig({
    images: snap.images,
    config: {
      image_name: 'win11.wim',
      layout_mode: 'custom',
      custom_partitions: good.payload.custom_partitions,
    },
  });
  assert.equal(summary.deploy.value, 'Tùy chỉnh: C: 100G • D: dư');
});

test('formatDiskOptionLabel, formatHardwareSummary, and formatApproveAllSummary format rich metadata clearly', () => {
  const gib = 1024 * 1024 * 1024;
  const nvmeLabel = app.formatDiskOptionLabel({
    path: '/dev/nvme0n1',
    model: 'Samsung 980',
    size_bytes: 256 * gib,
    transport: 'nvme',
    media_type: 'ssd',
    removable: false,
    part_table: 'gpt',
  });
  assert.match(nvmeLabel, /\/dev\/nvme0n1/);
  assert.match(nvmeLabel, /SSD • NVMe/);
  assert.match(nvmeLabel, /256\.0 GiB/);
  assert.match(nvmeLabel, /GPT/);

  const usbLabel = app.formatDiskOptionLabel({
    path: '/dev/sdb',
    model: 'SanDisk Ultra',
    size_bytes: 32 * gib,
    transport: 'usb',
    removable: true,
    part_table: 'mbr',
  });
  assert.match(usbLabel, /⚠/);
  assert.match(usbLabel, /USB\/Di động/);

  const hw = app.formatHardwareSummary({
    cpu_model: 'Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz',
    cpu_cores: 6,
    cpu_threads: 12,
    ram_bytes: 16 * gib,
    nic: { name: 'enp3s0', speed_mbps: 1000, driver: 'r8169' },
    gpus: [{ vendor_id: '8086', device_id: '9bc8', name: 'Intel UHD Graphics 630' }],
  });
  assert.match(hw, /i5-10400 \(6C\/12T\)/);
  assert.match(hw, /16\.0 GB RAM/);
  assert.match(hw, /1000 Mbps/);
  assert.match(hw, /Intel UHD Graphics 630/);

  assert.match(app.formatApproveAllSummary({ approved: 3, skipped: 1 }), /Đã duyệt 3 máy; bỏ qua 1 máy/);
  assert.match(app.formatApproveAllSummary({ approved: 4, skipped: 0 }), /Đã duyệt hàng loạt 4 máy/);
});

test('Custom partition editor, Hardware Detail modal, and Per-Client Layout modal exist with safe DOM rendering', () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, 'style.css'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');

  assert.match(html, /value="custom"/);
  assert.match(html, /id="cfg-custom-partitions-box"/);
  assert.match(html, /id="btn-add-custom-part"/);
  assert.match(html, /id="client-detail-modal"/);
  assert.match(html, /id="identity-form"/);
  assert.match(html, /id="detail-hw-grid"/);
  assert.match(html, /id="detail-disks-list"/);
  assert.match(html, /id="client-layout-modal"/);
  assert.match(html, /id="cl-capacity-bar"/);
  assert.match(css, /\.custom-part-row\b/);
  assert.match(css, /\.usb-danger-box\b/);
  assert.match(css, /\.capacity-block-box\b/);
  assert.match(css, /\.hw-spec-grid\b/);

  // Ensure hardware detail and disk modal sections never use innerHTML on untrusted device strings
  assert.doesNotMatch(js, /detailHwGrid\.innerHTML/);
  assert.doesNotMatch(js, /detailDisksList\.innerHTML/);
  assert.doesNotMatch(js, /clCapacityBar\.innerHTML/);
});


test('Network health, multicast readiness probe, AIMD banner, auto-tune payload, and client network badges', () => {
  const health = app.formatNetworkHealthSummary(
    {
      server: { interface_name: 'enp2s0', speed_mbps: 1000, duplex: 'full' },
      auto_tune_enabled: true,
      total_throughput_mbps: 106.5,
      link_utilization_pct: 89.2,
      concurrency_throttled: true,
      concurrency_throttle_reason: 'Tổng băng thông 106.5 MB/s đạt 89% NIC',
      multicast_probe: { status: 'degraded', avg_loss_percent: 2.4 },
      alerts: [
        { severity: 'warn', code: 'high_link_util', message: 'Đang giữ slot', suggestion: 'Chờ giảm dưới 70%' },
        { severity: 'error', code: 'client_100m', message: 'PC-03 chỉ đạt 100 Mbps', suggestion: 'Kiểm tra dây LAN' },
      ],
    },
    { network_auto_tune: true }
  );
  assert.match(health.serverText, /1 Gbps/);
  assert.equal(health.serverTone, 'ok');
  assert.equal(health.loadTone, 'warn');
  assert.match(health.autoTuneText, /Đang giữ slot/);
  assert.equal(health.autoTuneTone, 'warn');
  assert.equal(health.multicastProbe.tone, 'warn');
  assert.equal(health.alertCount, 2);
  assert.equal(health.errorCount, 1);
  assert.equal(health.topAlert.code, 'client_100m');

  assert.equal(app.formatMulticastProbeBadge({ status: 'good', avg_loss_percent: 0.2 }).tone, 'ok');
  assert.equal(app.formatMulticastProbeBadge({ status: 'unsupported' }).tone, 'err');
  assert.equal(app.formatMulticastProbeBadge({ status: 'running' }).tone, 'info');

  const banner = app.formatMulticastBanner(
    { multicast_enabled: true, multicast_min_clients: 2 },
    {
      available: true,
      active: true,
      session_id: 'mc-7',
      image_name: 'win11.img.zst',
      port_base: 9000,
      active_clients: 5,
      speed_mbps: 74.5,
      target_bitrate_mbps: 600,
      ceiling_bitrate_mbps: 800,
      adaptive_enabled: true,
      retransmit_rate_pct: 4.2,
      retransmissions: 18,
      evicted_clients: 1,
      top_nack_client_id: 'aa-bb-cc-00-00-02',
      top_nack_client_name: 'May-02',
      top_nack_count: 14,
    }
  );
  assert.equal(banner.visible, true);
  assert.equal(banner.active, true);
  assert.match(banner.metaText, /74\.5 MB\/s/);
  assert.match(banner.metaText, /AIMD: 600 Mbps \/ trần 800 Mbps/);
  assert.match(banner.metaText, /4\.2%/);
  assert.match(banner.metaText, /May-02 \(14 NACK\)/);
  assert.equal(banner.topNackClientId, 'aa-bb-cc-00-00-02');
  assert.equal(banner.topNackCount, 14);

  const clientNet = app.formatClientNetworkSummary({
    registration: {
      nic: { name: 'eth0', speed_mbps: 100, duplex: 'half', rx_errors: 12, tx_dropped: 4 },
    },
    network_probe: { rtt_ms: 0.8, throughput_mbps: 92 },
    bottleneck: 'network',
    multicast_kicked: true,
  });
  const texts = clientNet.badges.map((b) => b.text);
  assert.ok(texts.some((t) => t.includes('100 Mbps Half')));
  assert.ok(texts.some((t) => t.includes('16 lỗi/drop gói')));
  assert.ok(texts.some((t) => t.includes('92 Mbps')));
  assert.ok(texts.includes('Nghẽn mạng'));
  assert.ok(texts.includes('Đã loại Multicast'));

  const cfgDefault = app.buildConfigPayload({ image_name: 'win.tbi' }, { dhcp_mode: 'proxy', config: {} });
  assert.equal(cfgDefault.error, '');
  assert.equal(cfgDefault.payload.network_auto_tune, true);

  const cfgDisabled = app.buildConfigPayload(
    { image_name: 'win.tbi', network_auto_tune: false },
    { dhcp_mode: 'proxy', config: { network_auto_tune: true } }
  );
  assert.equal(cfgDisabled.payload.network_auto_tune, false);

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, 'style.css'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, 'app.js'), 'utf8');
  assert.match(html, /id="section-network-health"/);
  assert.match(html, /id="network-diag-modal"/);
  assert.match(html, /id="cfg-net-autotune"/);
  assert.match(html, /id="btn-multicast-kick-top"/);
  assert.match(css, /\.network-health-bar\b/);
  assert.match(css, /\.net-pill-err\b/);
  assert.match(css, /\.netdiag-table\b/);
  assert.doesNotMatch(js, /netDiagServerGrid\.innerHTML/);
  assert.doesNotMatch(js, /netDiagMCTable\.innerHTML/);
  assert.doesNotMatch(js, /netDiagAlertsList\.innerHTML/);
  assert.doesNotMatch(js, /netDiagClientsTable\.innerHTML/);
});

test('Office 365 config integrates with hasPostInstallItems, summarizeActiveConfig, and buildConfigPayload', () => {
  assert.equal(app.hasPostInstallItems({ office365: { enabled: false } }), false);
  assert.equal(app.hasPostInstallItems({ office365: { enabled: true, product_id: 'O365ProPlusRetail' } }), true);

  const summary = app.summarizeActiveConfig({
    config: {
      post_install: {
        enabled: true,
        office365: { enabled: true, product_id: 'ProPlus2024Volume' },
      },
    },
    windows_runner: { available: true },
  });
  assert.match(summary.postInstall.meta, /Office \(ProPlus2024Volume\)/);

  const ok = app.buildConfigPayload({
    pi_enabled: true,
    pi_office365: {
      enabled: true,
      product_id: 'ProPlus2024Volume',
      extra_products: ['VisioPro2024Volume'],
      arch: '64',
      channel: 'PerpetualVL2024',
      languages: ['en-us', 'vi-vn'],
      apps: ['Word', 'Excel', 'PowerPoint'],
      shared_computer_licensing: true,
      remove_msi: true,
      pid_key: 'abcde-12345-fghij-67890-klmno',
    },
  }, {});
  assert.equal(ok.error, '');
  assert.equal(ok.payload.post_install.office365.product_id, 'ProPlus2024Volume');
  assert.equal(ok.payload.post_install.office365.pid_key, 'ABCDE-12345-FGHIJ-67890-KLMNO');
  assert.deepEqual(ok.payload.post_install.office365.extra_products, ['VisioPro2024Volume']);

  const badKey = app.buildConfigPayload({
    pi_enabled: true,
    pi_office365: {
      enabled: true,
      product_id: 'ProPlus2024Volume',
      languages: ['en-us'],
      apps: ['Word'],
      pid_key: 'BAD',
    },
  }, {});
  assert.notEqual(badKey.error, '');
  assert.equal(badKey.errorTab, 'postinstall');

  assert.equal(app.defaultOfficeChannelForProduct('ProPlus2024Volume'), 'PerpetualVL2024');
  assert.equal(app.defaultOfficeChannelForProduct('O365ProPlusRetail'), 'Current');
});

test('LAN Scanner helpers filter hosts and classify server, ready, PXE, and firewall-suspected states', () => {
  const hosts = [
    { ip: '192.168.50.1', is_server: true, ping_ok: true },
    { ip: '192.168.50.20', mac: 'aa:bb:cc:dd:ee:20', known_name: 'LAB-PC-01', ping_ok: true, smb_open: true },
    { ip: '192.168.50.21', mac: 'aa:bb:cc:dd:ee:21', firewall_suspected: true },
  ];
  assert.equal(app.filterLANScanHosts(hosts, '').length, 3);
  assert.equal(app.filterLANScanHosts(hosts, 'lab-pc-01').length, 1);
  assert.equal(app.filterLANScanHosts(hosts, 'ee:21')[0].ip, '192.168.50.21');

  assert.match(app.formatLANScanHostStatus(hosts[0]).text, /Máy chủ/);
  assert.match(app.formatLANScanHostStatus(hosts[1]).text, /LAN\/SMB/);
  assert.match(app.formatLANScanHostStatus(hosts[2]).text, /Firewall/);

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="btn-lan-scan-open"/);
  assert.match(html, /id="lan-scan-modal"/);
  assert.match(html, /href="\/lan\/fix\.cmd"/);
});

test('Runtime Network & PXE helpers suggest standalone pools, format badges, and keep DOM invariants', () => {
  const pool = app.suggestStandalonePoolForIP('192.168.50.1');
  assert.deepEqual(pool, { start: '192.168.50.100', end: '192.168.50.200' });
  assert.deepEqual(app.suggestStandalonePoolForIP('invalid'), { start: '', end: '' });

  const running = app.formatRuntimeNetworkBadge({ ip: '192.168.50.1', pxe_state: 'running' }, null);
  assert.equal(running.dotClass, 'dot-on');
  assert.match(running.label, /192\.168\.50\.1/);

  const standby = app.formatRuntimeNetworkBadge({ ip: '10.0.0.5', pxe_state: 'standby' }, null);
  assert.equal(standby.dotClass, 'dot-warn');

  const errBadge = app.formatRuntimeNetworkBadge({ ip: '10.0.0.5', pxe_state: 'error' }, null);
  assert.equal(errBadge.dotClass, 'dot-off');

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="btn-runtime-net-badge"/);
  assert.match(html, /id="runtime-pxe-banner"/);
  assert.match(html, /data-config-tab="servernet"/);
  assert.match(html, /id="cfg-pane-servernet"/);
  assert.match(html, /id="btn-rt-net-apply"/);
});

test('Windows Online Agents tab helpers, dispatch validation, PXE opt-in, and DOM invariants work cleanly', () => {
  const stats = app.summarizeWinAgents([
    { id: 'a1', state: 'online' },
    { id: 'a2', state: 'busy' },
    { id: 'a3', state: 'uninstalling' },
    { id: 'a4', state: 'offline' },
  ]);
  assert.deepEqual(stats, { total: 4, online: 3, busy: 2, offline: 1 });

  // Validation errors
  assert.notEqual(app.buildWinAgentDispatchPayload([], 'run_manifest', ['drivers']).error, '');
  assert.notEqual(app.buildWinAgentDispatchPayload(['a1'], 'run_manifest', []).error, '');
  assert.notEqual(app.buildWinAgentDispatchPayload(['a1'], 'bogus', ['drivers']).error, '');

  // Valid run_manifest deduplicates IDs and filters groups
  const runRes = app.buildWinAgentDispatchPayload(['a1', 'a1', 'a2'], 'run_manifest', ['drivers', 'apps', 'unknown']);
  assert.equal(runRes.error, '');
  assert.deepEqual(runRes.payload, {
    agent_ids: ['a1', 'a2'],
    action: 'run_manifest',
    groups: ['drivers', 'apps'],
  });

  // Valid uninstall and UWF freeze/unfreeze without groups
  const uninstRes = app.buildWinAgentDispatchPayload(['a1'], 'uninstall', []);
  assert.equal(uninstRes.error, '');
  assert.deepEqual(uninstRes.payload, { agent_ids: ['a1'], action: 'uninstall' });
  assert.deepEqual(app.buildWinAgentDispatchPayload(['a1'], 'uwf_freeze', []).payload, { agent_ids: ['a1'], action: 'uwf_freeze' });
  assert.deepEqual(app.buildWinAgentDispatchPayload(['a1'], 'uwf_unfreeze', []).payload, { agent_ids: ['a1'], action: 'uwf_unfreeze' });

  // Custom per-item selection validation and summary
  assert.notEqual(app.buildWinAgentDispatchPayload(['a1'], 'run_manifest', null, {}).error, '');
  const customRes = app.buildWinAgentDispatchPayload(['a1'], 'run_manifest', null, {
    online_drivers: true,
    winget_packages: ['Google.Chrome', 'google.chrome', '7zip.7zip'],
    builtin_tasks: ['disable_windows_update'],
    lan_fix: true,
  });
  assert.equal(customRes.error, '');
  assert.deepEqual(customRes.payload.custom.winget_packages, ['Google.Chrome', '7zip.7zip']);
  assert.equal(customRes.payload.custom.online_drivers, true);
  assert.equal(customRes.payload.custom.lan_fix, true);
  assert.equal(app.summarizeWinAgentCustomSelection(customRes.payload.custom).total, 5);

  // PXE opt-in install_win_agent
  assert.equal(app.hasPostInstallItems({ install_win_agent: true }), true);
  const cfgRes = app.buildConfigPayload({
    image_name: 'win11.tbi',
    pi_enabled: true,
    pi_install_win_agent: true,
  }, { dhcp_mode: 'proxy', images: [{ name: 'win11.tbi', engine: 'terabyte' }] });
  assert.equal(cfgRes.error, '');
  assert.equal(cfgRes.payload.post_install.install_win_agent, true);

  // Nested registration view model extraction
  const vm = app.extractWinAgentViewModel({
    id: '18:60:24:ef:3b:20',
    display_name: 'PC-05',
    state: 'busy',
    progress_percent: 42,
    current_step: 'Cài driver',
    registration: {
      id: '18:60:24:ef:3b:20',
      hostname: 'PC-05',
      ip: '192.168.1.106',
      model: 'HP ProDesk 400 G5',
      os_version: 'Windows 10 Pro',
      arch: 'amd64',
      agent_version: 'v1.4.0',
    },
  });
  assert.equal(vm.displayName, 'PC-05');
  assert.equal(vm.ip, '192.168.1.106');
  assert.equal(vm.mac, '18:60:24:ef:3b:20');
  assert.equal(vm.model, 'HP ProDesk 400 G5');
  assert.equal(vm.osVersion, 'Windows 10 Pro');
  assert.equal(vm.arch, 'amd64');
  assert.equal(vm.agentVersion, 'v1.4.0');
  assert.equal(vm.progress, 42);

  // DOM invariants
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /data-nav="winagents"/);
  assert.match(html, /id="section-winagents"/);
  assert.match(html, /href="\/win\/install-agent\.cmd"/);
  assert.match(html, /href="\/win\/run\.cmd"/);
  assert.match(html, /href="\/win\/uninstall-agent\.cmd"/);
  assert.match(html, /id="btn-dl-winagent-uninstall"/);
  assert.match(html, /id="btn-wa-dispatch-uwf-freeze"/);
  assert.match(html, /id="btn-wa-dispatch-uwf-unfreeze"/);
  assert.match(html, /id="btn-wa-dispatch-uninstall"/);
  assert.match(html, /id="wa-pane-apps"/);
  assert.match(html, /id="wa-pane-utilities"/);
  assert.match(html, /id="wa-pane-system"/);
  assert.match(html, /id="wa-winget-presets"/);
  assert.match(html, /id="wa-builtin-tasks"/);
  assert.match(html, /id="cfg-pi-install-winagent"/);
  assert.doesNotMatch(html, /\bbtn-secondary\b/);
});

test('formatServerUpdateBadge covers all update lifecycle states and DOM invariants hold', () => {
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'idle' }), {
    label: 'v1.2.0 · Kiểm tra cập nhật',
    dotClass: 'dot-muted',
    canApply: false,
    tone: '',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'checking' }), {
    label: 'Đang kiểm tra...',
    dotClass: 'dot-warn',
    canApply: false,
    tone: 'warn',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'available', update_available: true }), {
    label: 'Có bản cập nhật mới',
    dotClass: 'dot-warn',
    canApply: true,
    tone: 'warn',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'updating' }), {
    label: 'Đang cập nhật...',
    dotClass: 'dot-warn',
    canApply: false,
    tone: 'warn',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'updated', restart_required: true }), {
    label: 'Cần khởi động lại',
    dotClass: 'dot-ok',
    canApply: false,
    tone: 'ok',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'up_to_date' }), {
    label: 'v1.2.0 · Mới nhất',
    dotClass: 'dot-ok',
    canApply: false,
    tone: 'ok',
  });
  assert.deepEqual(app.formatServerUpdateBadge({ current_version: 'v1.2.0', state: 'error' }), {
    label: 'v1.2.0 · Lỗi kiểm tra',
    dotClass: 'dot-off',
    canApply: false,
    tone: 'error',
  });

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="btn-server-update-pill"/);
  assert.match(html, /id="server-update-modal"/);
  assert.match(html, /id="btn-upd-check"/);
  assert.match(html, /id="btn-upd-apply"/);
});

test('LAN Scanner supports numeric IP, natural name, ping, port, and status sorting plus status filter', () => {
  const hosts = [
    { ip: '192.168.1.100', mac: '18:60:24:e8:4d:1d', known_name: '', ping_ok: false, smb_open: false, firewall_suspected: true },
    { ip: '192.168.1.9', mac: '18:60:24:ef:3b:20', known_name: 'PC-25', ping_ok: true, ping_rtt_ms: 2.5, smb_open: true },
    { ip: '192.168.1.106', mac: '40:b0:34:fa:b2:fb', known_name: 'PC-5', ping_ok: true, ping_rtt_ms: 1.0, smb_open: true },
    { ip: '192.168.1.1', mac: 'a8:29:48:20:6b:48', known_name: '', ping_ok: true, ping_rtt_ms: 0.8, smb_open: false },
  ];

  // Numeric IPv4 sort (192.168.1.9 comes before 192.168.1.100)
  assert.deepEqual(
    app.sortLANScanHosts(hosts, 'ip', 'asc').map((h) => h.ip),
    ['192.168.1.1', '192.168.1.9', '192.168.1.100', '192.168.1.106']
  );

  // Natural name sort (PC-5 before PC-25, unnamed hosts always last)
  assert.deepEqual(
    app.sortLANScanHosts(hosts, 'name', 'asc').map((h) => h.known_name || h.ip),
    ['PC-5', 'PC-25', '192.168.1.1', '192.168.1.100']
  );

  // Ping sort (fastest first, blocked/timeout always last)
  assert.deepEqual(
    app.sortLANScanHosts(hosts, 'ping', 'asc').map((h) => h.ip),
    ['192.168.1.1', '192.168.1.106', '192.168.1.9', '192.168.1.100']
  );

  // Status sort (Firewall suspected first after server)
  assert.equal(app.sortLANScanHosts(hosts, 'status', 'asc')[0].ip, '192.168.1.100');

  // Status filter
  assert.deepEqual(app.filterLANScanHosts(hosts, '', 'firewall').map((h) => h.ip), ['192.168.1.100']);
  assert.deepEqual(app.filterLANScanHosts(hosts, '', 'ready').map((h) => h.ip), ['192.168.1.9', '192.168.1.106']);
  assert.deepEqual(app.filterLANScanHosts(hosts, '', 'ping_only').map((h) => h.ip), ['192.168.1.1']);

  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  assert.match(html, /id="lanscan-status-filter"/);
});

test('Client Portal and Admin Auth DOM invariants', () => {
  const html = fs.readFileSync(path.join(__dirname, 'index.html'), 'utf8');
  for (const id of [
    'client-portal',
    'portal-dl-install-agent',
    'portal-dl-fix-lan',
    'portal-dl-run-once',
    'portal-dl-uninstall-agent',
    'admin-login-form',
    'admin-pin-input',
    'btn-admin-login',
    'btn-admin-logout',
    'cfg-admin-pin',
  ]) {
    assert.ok(html.includes(`id="${id}"`), `index.html missing id="${id}"`);
  }
});
