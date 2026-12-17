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

test('shouldShowConfigNavDot hides redundant dirty dot when config section is already visible', () => {
  assert.equal(app.shouldShowConfigNavDot(false, 'clients'), false);
  assert.equal(app.shouldShowConfigNavDot(true, 'all'), false);
  assert.equal(app.shouldShowConfigNavDot(true, 'config'), false);
  assert.equal(app.shouldShowConfigNavDot(true, 'clients'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'plugins'), true);
  assert.equal(app.shouldShowConfigNavDot(true, 'logs'), true);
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
    'Đã lưu cấu hình (tự động tắt Post-Install vì chưa chọn driver, công cụ, script hoặc quy tắc model nào).'
  );

  const normalFeedback = app.formatSaveConfigFeedback({
    requestedPostInstall: { enabled: true, driver_pack: 'AllDrivers' },
    savedConfig: { post_install: { enabled: true } },
    configPersisted: true,
  });
  assert.equal(normalFeedback, 'Đã lưu cấu hình vào config.json!');
});
