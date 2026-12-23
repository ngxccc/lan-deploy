export type DHCPMode = "proxy" | "standalone";
export type LayoutMode = "split_cd" | "full_c" | "custom";
export type PostAction = "reboot" | "shutdown" | "idle";
export type PostInstallHook = "runonce" | "setupcomplete";
export type FirmwareMode = "legacy" | "uefi";
export type EngineType = "terabyte" | "partclone" | "wimlib";
export type ClientState =
  | "pending_approval"
  | "queued"
  | "deploying"
  | "post_deploy"
  | "post_install"
  | "completed"
  | "failed"
  | "rejected";
export type WinAgentState = "online" | "busy" | "offline" | "uninstalling";
export type WinAgentAction =
  | "run_manifest"
  | "reboot"
  | "shutdown"
  | "uninstall"
  | "uwf_freeze"
  | "uwf_unfreeze"
  | "run_script"
  | "collect_files";
export type UWFState =
  | ""
  | "unsupported"
  | "not_installed"
  | "disabled"
  | "enabled"
  | "pending_enable"
  | "pending_disable";
export type ConsoleLogLevel = "info" | "ok" | "warn" | "err";

export interface CustomPartitionSpec {
  label: string;
  size_gb: number;
  fill_remaining?: boolean;
}

export interface ModelDriverRule {
  model_pattern: string;
  driver_pack: string;
}

export interface OnlineInstaller {
  name: string;
  url: string;
  silent_args?: string;
  sha256?: string;
}

export interface Office365Config {
  enabled: boolean;
  channel?: string;
  product_id?: string;
  extra_products?: string[];
  languages?: string[];
  arch?: string;
  apps?: string[];
  shared_computer_licensing?: boolean;
  remove_msi?: boolean;
  update_enabled?: boolean;
  pin_icons_to_taskbar?: boolean;
  pid_key?: string;
  smb_source_path?: string;
  smb_username?: string;
  smb_password?: string;
}

export interface PostInstallConfig {
  enabled: boolean;
  hook?: PostInstallHook;
  driver_pack?: string;
  nic_driver_pack?: string;
  driver_tool?: string;
  online_drivers?: boolean;
  driver_model_rules?: ModelDriverRule[];
  scripts?: string[];
  winget_packages?: string[];
  online_installers?: OnlineInstaller[];
  builtin_tasks?: string[];
  office365?: Office365Config;
  skip_oobe?: boolean;
  oobe_username?: string;
  install_win_agent?: boolean;
  win_agent_token?: string;
  reboot_after?: boolean;
  keep_staged_files?: boolean;
}

export interface RuntimeNetworkConfig {
  mode: DHCPMode;
  interface: string;
  ip: string;
  pool_start?: string;
  pool_end?: string;
  mask?: string;
  pxe_enabled?: boolean;
}

export interface DeployConfig {
  image_name: string;
  engine: EngineType;
  layout_mode: LayoutMode;
  c_size_gb: number;
  custom_partitions?: CustomPartitionSpec[];
  allow_scale_down: boolean;
  max_concurrency: number;
  auto_approve: boolean;
  sync_rtc: boolean;
  assign_hostname: boolean;
  hostname_prefix: string;
  hostname_start_num: number;
  post_action: PostAction;
  tbi_image_part_id?: string;
  smb_share_url?: string;
  smb_username?: string;
  smb_password?: string;
  has_smb_password?: boolean;
  clear_smb_password?: boolean;
  multicast_enabled: boolean;
  multicast_min_clients: number;
  multicast_wait_sec: number;
  multicast_port_base: number;
  multicast_max_bitrate?: string;
  network_auto_tune: boolean;
  post_install: PostInstallConfig;
  network?: RuntimeNetworkConfig;
  agent_token?: string;
  admin_pin?: string;
  has_admin_pin?: boolean;
}

export interface ImageFile {
  name: string;
  size_bytes: number;
  engine: EngineType;
  engine_ready: boolean;
  mod_time?: string;
}

export interface PluginStatus {
  engine: EngineType;
  display_name: string;
  available: boolean;
  binary_path?: string;
  notes?: string;
}

export interface PostInstallItem {
  name: string;
  size_bytes?: number;
  is_archive?: boolean;
  kind?: string;
  available?: boolean;
  notes?: string;
}

export interface BuiltinTaskSpec {
  id: string;
  title: string;
  category: string;
  description?: string;
}

export interface WingetPresetSpec {
  id: string;
  title: string;
  description?: string;
}

export interface PostInstallCatalog {
  drivers: PostInstallItem[];
  tools: PostInstallItem[];
  scripts: PostInstallItem[];
  builtin_tasks: BuiltinTaskSpec[];
  winget_presets: WingetPresetSpec[];
}

export interface DiskPartitionInfo {
  path: string;
  size_bytes: number;
  fs_type?: string;
  label?: string;
}

export interface DiskInfo {
  path: string;
  model: string;
  serial?: string;
  size_bytes: number;
  transport: string;
  media_type?: string;
  removable: boolean;
  part_table: string;
  partitions?: DiskPartitionInfo[];
}

export interface GPUInfo {
  vendor_id?: string;
  device_id?: string;
  name?: string;
}

export interface NICInfo {
  name?: string;
  speed_mbps?: number;
  duplex?: string;
  mtu?: number;
  link_up?: boolean;
  is_wireless?: boolean;
  driver?: string;
  rx_errors?: number;
  tx_errors?: number;
  rx_dropped?: number;
  tx_dropped?: number;
}

export interface CapturePartition {
  path: string;
  fs_type?: string;
  size?: string;
  label?: string;
  has_kernel?: boolean;
  bitlocker?: boolean;
  hibernated?: boolean;
}

export interface ClientRegistration {
  mac: string;
  ip: string;
  model?: string;
  vendor?: string;
  serial?: string;
  asset_tag?: string;
  board_vendor?: string;
  board_name?: string;
  bios_version?: string;
  cpu_model?: string;
  cpu_cores?: number;
  cpu_threads?: number;
  cpu_has_avx?: boolean;
  gpus?: GPUInfo[];
  nic?: NICInfo;
  existing_hostname?: string;
  ram_bytes: number;
  firmware: FirmwareMode;
  secure_boot?: boolean;
  cifs_supported?: boolean;
  arch: string;
  mode?: "deploy" | "capture";
  capture_partitions?: CapturePartition[];
  disks: DiskInfo[];
}

export interface ClientLayoutOverride {
  layout_mode?: LayoutMode;
  c_size_gb?: number;
  custom_partitions?: CustomPartitionSpec[];
}

export interface ClientNetworkProbe {
  measured_at?: string;
  rtt_ms?: number;
  throughput_mbps?: number;
  probe_bytes?: number;
  error?: string;
}

export interface TBIImagePartition {
  id: string;
  label?: string;
  fs_type?: string;
  size?: string;
  raw_line?: string;
}

export interface ClientStatus {
  id: string;
  display_name?: string;
  machine_label?: string;
  default_hostname?: string;
  machine_notes?: string;
  short_code?: string;
  registration: ClientRegistration;
  state: ClientState;
  target_disk?: string;
  allow_removable_disk?: boolean;
  layout_override?: ClientLayoutOverride;
  capacity_error?: string;
  usable_disk_gib?: number;
  assigned_hostname?: string;
  queue_position?: number;
  progress_percent: number;
  speed_mbps: number;
  current_step: string;
  error_message?: string;
  warnings?: string[];
  network_probe?: ClientNetworkProbe;
  network_warnings?: string[];
  bottleneck?: string;
  force_unicast?: boolean;
  multicast_kicked?: boolean;
  first_seen?: string;
  last_seen?: string;
  started_at?: string;
  finished_at?: string;
  capture_output_name?: string;
  tbi_partitions?: TBIImagePartition[];
  has_postinstall_log?: boolean;
  postinstall_log_updated_at?: string;
}

export interface SMBDetectionInfo {
  detected_url?: string;
  suggested_url?: string;
  share_name?: string;
  images_dir?: string;
  setup_command?: string;
  captures_detected_url?: string;
  captures_dir?: string;
}

export interface MulticastStatus {
  available: boolean;
  binary_path?: string;
  notes?: string;
  active: boolean;
  session_id?: string;
  image_name?: string;
  waiting_clients: number;
  active_clients: number;
  port_base?: number;
  last_error?: string;
  speed_mbps?: number;
  target_bitrate_mbps?: number;
  ceiling_bitrate_mbps?: number;
  adaptive_enabled?: boolean;
  retransmit_rate_pct?: number;
  retransmissions?: number;
  bytes_sent?: number;
  total_bytes?: number;
  evicted_clients?: number;
  top_nack_client_id?: string;
  top_nack_client_name?: string;
  top_nack_count?: number;
}

export type MulticastProbeStatus = "unknown" | "running" | "good" | "degraded" | "unsupported";

export interface MulticastProbeClientResult {
  probe_id?: string;
  client_id: string;
  display_name?: string;
  link_speed_mbps?: number;
  packets_sent?: number;
  packets_received?: number;
  nack_chunks?: number;
  loss_percent: number;
  throughput_mbps?: number;
  rtt_ms?: number;
  status?: MulticastProbeStatus;
  error?: string;
}

export interface MulticastProbeReport {
  status: MulticastProbeStatus;
  socket_ok: boolean;
  socket_error?: string;
  checked_at?: string;
  summary?: string;
  recommendation?: string;
  total_clients?: number;
  reachable_clients?: number;
  avg_loss_percent?: number;
  min_throughput_mbps?: number;
  clients?: MulticastProbeClientResult[];
}

export interface ClientLogResponse {
  client_id: string;
  log: string;
  size_bytes: number;
  truncated: boolean;
  updated_at: string;
}

export interface ServerNetworkInfo {
  interface_name?: string;
  ip?: string;
  speed_mbps?: number;
  duplex?: string;
  mtu?: number;
  link_up?: boolean;
  is_wireless?: boolean;
  driver?: string;
  rx_errors?: number;
  tx_errors?: number;
  rx_dropped?: number;
  tx_dropped?: number;
}

export interface NetworkAlert {
  severity: string;
  code: string;
  client_id?: string;
  message: string;
  suggestion?: string;
}

export interface NetworkHealthSnapshot {
  server?: ServerNetworkInfo;
  auto_tune_enabled?: boolean;
  total_throughput_mbps?: number;
  link_utilization_pct?: number;
  concurrency_throttled?: boolean;
  concurrency_throttle_reason?: string;
  active_probe_client_id?: string;
  multicast_probe?: MulticastProbeReport;
  alerts?: NetworkAlert[];
}

export interface LANScanHost {
  ip: string;
  mac?: string;
  hostname?: string;
  known_name?: string;
  known_model?: string;
  known_pxe_state?: ClientState;
  ping_ok: boolean;
  ping_rtt_ms?: number;
  smb_open: boolean;
  rdp_open: boolean;
  firewall_suspected?: boolean;
  is_server?: boolean;
}

export interface LANScanReport {
  scanning: boolean;
  subnet?: string;
  scanned_hosts: number;
  online_count: number;
  known_count: number;
  firewall_suspected_count: number;
  started_at?: string;
  completed_at?: string;
  error?: string;
  fix_cmd_url?: string;
  hosts: LANScanHost[];
}

export interface NetworkInterfaceOption {
  name: string;
  ip: string;
  netmask?: string;
  mac?: string;
  suggested_pool_start?: string;
  suggested_pool_end?: string;
}

export interface RuntimeNetworkStatus {
  mode: DHCPMode;
  interface: string;
  ip: string;
  pool_start?: string;
  pool_end?: string;
  mask?: string;
  http_port: number;
  root_dir?: string;
  pxe_enabled: boolean;
  pxe_active: boolean;
  pxe_state: string;
  pxe_error?: string;
  standby_reason?: string;
  cli_overridden?: boolean;
  busy?: boolean;
  busy_reason?: string;
  interfaces: NetworkInterfaceOption[];
}

export interface WinAgentRegistration {
  id: string;
  hostname: string;
  ip?: string;
  os_version?: string;
  arch?: string;
  model?: string;
  agent_version?: string;
  agent_sha256?: string;
  uwf_state?: UWFState;
  missing_drivers_count?: number;
  running_as_service?: boolean;
}

export interface WinAgentStatus {
  id: string;
  display_name?: string;
  registration: WinAgentRegistration;
  state: WinAgentState;
  current_job_id?: string;
  current_action?: string;
  progress_percent?: number;
  current_step?: string;
  last_error?: string;
  warnings?: string[];
  has_log?: boolean;
  first_seen?: string;
  last_seen?: string;
}

export interface WinAgentCustomSelection {
  online_drivers?: boolean;
  use_config_drivers?: boolean;
  driver_pack?: string;
  winget_packages?: string[];
  scripts?: string[];
  include_office365?: boolean;
  builtin_tasks?: string[];
  lan_fix?: boolean;
}

export interface WinAgentScriptPayload {
  shell: "powershell" | "cmd";
  content: string;
  timeout_seconds?: number;
}

export interface WinAgentCollectPayload {
  paths: string[];
  label?: string;
  max_size_mb?: number;
  max_files?: number;
}

export interface UploadedFile {
  id: string;
  filename: string;
  stored_rel_path?: string;
  size_bytes: number;
  sha256?: string;
  sender?: string;
  hostname?: string;
  client_ip?: string;
  client_id?: string;
  source?: string;
  note?: string;
  uploaded_at: string;
}

export interface UploadsListResponse {
  items: UploadedFile[];
  total_bytes: number;
  upload_url?: string;
  uploads_dir?: string;
}

export interface WinAgentDispatchRequest {
  agent_ids: string[];
  action: WinAgentAction;
  groups?: string[];
  custom?: WinAgentCustomSelection;
  script?: WinAgentScriptPayload;
  collect?: WinAgentCollectPayload;
}

export interface WinAgentDispatchResponse {
  dispatched: number;
  skipped?: string[];
}

export interface WinAgentServerInfo {
  cluster_token: string;
  discovery_port: number;
  discovery_active: boolean;
  oneshot_cmd_url?: string;
  install_agent_cmd_url?: string;
  uninstall_agent_cmd_url?: string;
  online_count: number;
  busy_count: number;
}

export interface RuntimeNetworkUpdateRequest {
  mode: DHCPMode;
  interface: string;
  ip: string;
  pool_start: string;
  pool_end: string;
  mask: string;
  pxe_enabled: boolean;
  persist?: boolean;
}

export interface AutoShareSMBResponse {
  share_url: string;
  username?: string;
  share_name?: string;
  config?: DeployConfig;
}

export interface TeraByteDownloadResponse {
  ok: boolean;
  binary_path: string;
  size_bytes: number;
  source_entry: string;
  arch?: string;
  used_range: boolean;
  fallback_binary_path?: string;
  fallback_size_bytes?: number;
  fallback_source_entry?: string;
  fallback_warning?: string;
  plugins?: PluginStatus[];
}

export interface ServerUpdateComponent {
  name: string;
  target_rel_path?: string;
  size_bytes?: number;
  local_sha256?: string;
  remote_sha256?: string;
  update_available: boolean;
  updated?: boolean;
  missing_locally?: boolean;
}

export interface ServerUpdateStatus {
  current_version: string;
  current_sha256?: string;
  latest_version?: string;
  latest_sha256?: string;
  release_name?: string;
  release_url?: string;
  published_at?: string;
  asset_name?: string;
  asset_size_bytes?: number;
  components?: ServerUpdateComponent[];
  update_available: boolean;
  state?: string;
  message?: string;
  last_error?: string;
  last_checked_at?: string;
  restart_required?: boolean;
}

export interface Office365Status {
  cache_dir?: string;
  ready: boolean;
  has_setup_exe: boolean;
  has_office_data: boolean;
  file_count: number;
  total_bytes: number;
  can_auto_download: boolean;
  downloading: boolean;
  download_stage?: string;
  download_error?: string;
  last_updated?: string;
  postinstall_smb_url?: string;
  http_install_cmd_url?: string;
  smb_install_cmd_url?: string;
}

export interface RunnerArtifactMeta {
  os?: string;
  arch?: string;
  version?: string;
  available: boolean;
  size_bytes?: number;
  sha256?: string;
  download_path?: string;
  source?: string;
}

export interface ServerSnapshot {
  rev?: number;
  dhcp_mode: DHCPMode;
  server_ip: string;
  interface_name: string;
  http_port: number;
  pxe_active: boolean;
  config: DeployConfig;
  images: ImageFile[];
  winpe_isos?: string[];
  plugins: PluginStatus[];
  post_install?: PostInstallCatalog;
  office365?: Office365Status;
  windows_runner?: RunnerArtifactMeta;
  clients: ClientStatus[];
  active_slots: number;
  max_slots: number;
  smb_detection?: SMBDetectionInfo;
  multicast: MulticastStatus;
  network?: NetworkHealthSnapshot;
  lan_scan?: LANScanReport;
  runtime_network?: RuntimeNetworkStatus;
  win_agents?: WinAgentStatus[];
  win_agent?: WinAgentServerInfo;
  server_update?: ServerUpdateStatus;
  config_persisted?: boolean;
  config_restored?: boolean;
  server_time?: string;
}

export interface ClientDelta {
  base_rev: number;
  rev: number;
  clients?: ClientStatus[];
  removed_ids?: string[];
  active_slots?: number;
  max_slots?: number;
  multicast?: MulticastStatus;
  network?: NetworkHealthSnapshot;
  server_time?: string;
}

export interface AuthStatus {
  authenticated: boolean;
  is_loopback: boolean;
  has_admin_pin: boolean;
  office365_ready?: boolean;
}

export interface ConsoleLogEntry {
  seq: number;
  timestamp: string;
  level: ConsoleLogLevel | string;
  message: string;
}

export interface StartCaptureRequest {
  output_name: string;
  image_name?: string;
  engine?: EngineType;
  source_partition?: string;
  compression?: "lzx" | "xpress" | "lzms";
  post_action?: PostAction;
}
