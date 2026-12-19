export type DHCPMode = "proxy" | "standalone";
export type LayoutMode = "split_cd" | "single_c" | "custom";
export type PostAction = "reboot" | "shutdown" | "idle";
export type EngineType = "terabyte" | "partclone" | "wimlib";

export interface CustomPartitionSpec {
  label: string;
  size_gb: number;
  fill_remaining?: boolean;
  fs_type?: string;
}

export interface ModelDriverRule {
  model_pattern: string;
  driver_pack: string;
}

export interface OnlineInstaller {
  name: string;
  url: string;
  silent_args?: string;
}

export interface Office365Config {
  enabled: boolean;
  channel?: string;
  product_id?: string;
  language?: string;
  arch?: string;
  extra_products?: string[];
  languages?: string[];
  apps?: string[];
  exclude_apps?: string[];
  shared_computer_licensing?: boolean;
  remove_msi?: boolean;
  update_enabled?: boolean;
  pin_icons_to_taskbar?: boolean;
  pid_key?: string;
  smb_source_path?: string;
  smb_share_url?: string;
  smb_username?: string;
  smb_password?: string;
}

export interface PostInstallConfig {
  enabled: boolean;
  hook?: string;
  hook_mode?: string;
  driver_pack?: string;
  nic_driver_pack?: string;
  driver_tool?: string;
  tool_pack?: string;
  online_drivers?: boolean;
  driver_model_rules?: ModelDriverRule[];
  scripts?: string[];
  winget_packages?: string[];
  online_installers?: OnlineInstaller[];
  builtin_tasks?: string[];
  office365?: Office365Config | null;
  install_win_agent?: boolean;
  win_agent_token?: string;
  reboot_after?: boolean;
  keep_staged_files?: boolean;
}

export interface RuntimeNetworkConfig {
  mode?: DHCPMode;
  interface?: string;
  ip?: string;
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
  sync_rtc?: boolean;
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
  network?: RuntimeNetworkConfig | null;
  agent_token?: string;
  admin_pin?: string;
  has_admin_pin?: boolean;
}

export interface ImageFile {
  name: string;
  size_bytes: number;
  engine: EngineType;
  format?: string;
  ready?: boolean;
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
  is_dir?: boolean;
  kind?: string;
}

export interface BuiltinTaskSpec {
  id: string;
  name: string;
  category?: string;
  description?: string;
  reboot_recommended?: boolean;
}

export interface WingetPresetSpec {
  id: string;
  name: string;
  category?: string;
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

export interface ClientRegistration {
  mac: string;
  ip: string;
  firmware: string;
  arch?: string;
  cpu_model?: string;
  cpu_cores?: number;
  ram_bytes?: number;
  board_vendor?: string;
  board_product?: string;
  system_model?: string;
  serial_number?: string;
  nic_link_mbps?: number;
  disks: DiskInfo[];
}

export interface ClientLayoutOverride {
  layout_mode: LayoutMode;
  c_size_gb?: number;
  custom_partitions?: CustomPartitionSpec[];
  allow_scale_down?: boolean;
}

export interface ClientNetworkProbe {
  download_mbps?: number;
  rtt_ms?: number;
  link_mbps?: number;
  probed_at?: string;
}

export interface ClientStatus {
  id: string;
  display_name?: string;
  machine_label?: string;
  default_hostname?: string;
  machine_notes?: string;
  short_code?: string;
  registration: ClientRegistration;
  state: string;
  target_disk: string;
  allow_removable_disk?: boolean;
  layout_override?: ClientLayoutOverride | null;
  capacity_error?: string;
  usable_disk_gib?: number;
  assigned_hostname: string;
  queue_position: number;
  progress_percent: number;
  speed_mbps: number;
  current_step: string;
  error_message?: string;
  warnings?: string[];
  network_probe?: ClientNetworkProbe | null;
  network_warnings?: string[];
  bottleneck?: string;
  force_unicast?: boolean;
  multicast_kicked?: boolean;
  first_seen: string;
  last_seen: string;
  started_at?: string;
  finished_at?: string;
  has_postinstall_log?: boolean;
  postinstall_log_updated_at?: string;
}

export interface SMBDetectionInfo {
  detected_url?: string;
  suggested_url?: string;
  share_name?: string;
  images_dir?: string;
  setup_command?: string;
}

export interface MulticastStatus {
  available: boolean;
  notes?: string;
  active: boolean;
  session_id?: string;
  image_name?: string;
  port?: number;
  group_ip?: string;
  joined_clients?: number;
  min_clients?: number;
  wait_remaining_sec?: number;
  rate_mbps?: number;
  progress_percent?: number;
  phase?: string;
}

export interface NetworkHealthSnapshot {
  server_link_mbps?: number;
  server_nic?: string;
  auto_tune_enabled?: boolean;
  recommended_concurrency?: number;
  multicast_readiness?: string;
  multicast_readiness_notes?: string;
  warnings?: string[];
}

export interface LANScanHost {
  ip: string;
  mac?: string;
  hostname?: string;
  label?: string;
  online: boolean;
  known_name?: string;
  known_model?: string;
  known_pxe_state?: string;
  ping_ok?: boolean;
  ping_ms?: number;
  ping_rtt_ms?: number;
  smb_open?: boolean;
  rdp_open?: boolean;
  firewall_suspected?: boolean;
  pxe_registered?: boolean;
  win_agent_online?: boolean;
  is_server?: boolean;
  status?: string;
  notes?: string;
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
  ip: string;
  os_version: string;
  arch: string;
  model?: string;
  agent_version: string;
  binary_sha256?: string;
  uwf_state?: string;
  is_service?: boolean;
}

export interface WinAgentStatus {
  id: string;
  display_name?: string;
  registration: WinAgentRegistration;
  state: string;
  current_job_id?: string;
  current_action?: string;
  progress_percent?: number;
  current_step?: string;
  last_error?: string;
  warnings?: string[];
  has_log?: boolean;
  first_seen: string;
  last_seen: string;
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

export interface ServerUpdateComponent {
  name: string;
  target_rel_path?: string;
  current_sha256?: string;
  latest_sha256?: string;
  up_to_date?: boolean;
  requires_restart?: boolean;
  status?: string;
}

export interface ServerUpdateStatus {
  current_version: string;
  latest_version?: string;
  release_name?: string;
  release_url?: string;
  published_at?: string;
  asset_name?: string;
  asset_size_bytes?: number;
  components?: ServerUpdateComponent[];
  update_available: boolean;
  checking?: boolean;
  updating?: boolean;
  current_sha256?: string;
  latest_sha256?: string;
  state?: string;
  status?: string;
  message?: string;
  last_error?: string;
  last_checked_at?: string;
  restart_required?: boolean;
  error?: string;
}

export interface Office365Status {
  odt_ready?: boolean;
  payload_ready?: boolean;
  downloading?: boolean;
  progress?: string;
  error?: string;
  payload_size_bytes?: number;
}

export interface RunnerArtifactMeta {
  available: boolean;
  version?: string;
  sha256?: string;
  size_bytes?: number;
}

export interface ServerSnapshot {
  dhcp_mode: DHCPMode;
  server_ip: string;
  interface_name: string;
  http_port: number;
  pxe_active: boolean;
  config: DeployConfig;
  images: ImageFile[];
  winpe_isos: string[];
  plugins: PluginStatus[];
  post_install: PostInstallCatalog;
  office365?: Office365Status | null;
  windows_runner: RunnerArtifactMeta;
  clients: ClientStatus[];
  active_slots: number;
  max_slots: number;
  smb_detection: SMBDetectionInfo;
  multicast: MulticastStatus;
  network: NetworkHealthSnapshot;
  lan_scan?: LANScanReport | null;
  runtime_network?: RuntimeNetworkStatus | null;
  win_agents?: WinAgentStatus[];
  win_agent?: Record<string, unknown> | null;
  server_update?: ServerUpdateStatus | null;
  config_persisted?: boolean;
  config_restored?: boolean;
  server_time: string;
}

export interface AuthStatus {
  authenticated: boolean;
  is_loopback: boolean;
  has_admin_pin: boolean;
}

export interface ConsoleLogEntry {
  seq: number;
  timestamp: string;
  level: string;
  message: string;
}
