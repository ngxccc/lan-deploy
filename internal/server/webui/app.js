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
    winagents: 'Máy Windows (Online)',
    config: 'Cấu hình bung ảnh',
    plugins: 'Engine & WinPE',
    logs: 'Nhật ký hoạt động',
    console: 'Console Server',
  };

  const CONFIG_SUBTABS = ['servernet', 'general', 'network', 'postinstall', 'utilities'];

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
  const GIB_BYTES = 1024 * 1024 * 1024;
  const MIB_BYTES = 1024 * 1024;
  const UEFI_OVERHEAD_BYTES = 218 * MIB_BYTES;
  const LEGACY_OVERHEAD_BYTES = 2 * MIB_BYTES;
  const MIN_SUPPORTED_DISK_BYTES = 32 * GIB_BYTES;
  const MIN_DYNAMIC_DISK_BYTES = 2 * GIB_BYTES;
  const MIN_SCALE_DOWN_DISK_BYTES = 40 * GIB_BYTES;
  const MIN_DATA_PART_BYTES = 10 * GIB_BYTES;
  const MAX_CUSTOM_PARTITIONS = 4;
  const MAX_PARTITION_LABEL_BYTES = 32;
  const CUSTOM_DRIVE_LETTERS = ['C', 'D', 'E', 'F'];
  const DEFAULT_PARTITION_LABELS = ['Windows', 'Data', 'Apps', 'Backup'];

  function usableDiskBytes(diskSizeBytes, firmware) {
    const size = Number(diskSizeBytes) || 0;
    const overhead = firmware === 'uefi' ? UEFI_OVERHEAD_BYTES : LEGACY_OVERHEAD_BYTES;
    if (size <= overhead) return 0;
    return size - overhead;
  }

  function usableDiskGiB(diskSizeBytes, firmware) {
    return Math.round((usableDiskBytes(diskSizeBytes, firmware) / GIB_BYTES) * 10) / 10;
  }

  function formatGiB(bytes) {
    const b = Number(bytes) || 0;
    if (b <= 0) return '0 GiB';
    const gib = b / GIB_BYTES;
    return `${gib.toFixed(gib >= 1000 ? 0 : 1)} GiB`;
  }

  function isRemovableDisk(disk) {
    if (!disk) return false;
    return Boolean(disk.removable || String(disk.transport || '').toLowerCase() === 'usb');
  }

  function defaultCustomPartitions() {
    return [
      { label: 'Windows', size_gb: 100, fill_remaining: false },
      { label: 'Data', size_gb: 0, fill_remaining: true },
    ];
  }

  function normalizeCustomPartitions(rawSpecs) {
    const input = Array.isArray(rawSpecs) ? rawSpecs : [];
    if (input.length === 0) {
      return {
        partitions: [],
        fixedGB: 0,
        hasFill: false,
        error: 'Chế độ chia phân vùng tùy chỉnh cần ít nhất 1 phân vùng (C:).',
      };
    }
    if (input.length > MAX_CUSTOM_PARTITIONS) {
      return {
        partitions: [],
        fixedGB: 0,
        hasFill: false,
        error: `Chỉ hỗ trợ tối đa ${MAX_CUSTOM_PARTITIONS} phân vùng (C:, D:, E:, F:) để tương thích cả UEFI GPT và Legacy MBR.`,
      };
    }

    const partitions = [];
    let fixedGB = 0;
    let fillCount = 0;
    for (let i = 0; i < input.length; i++) {
      const row = input[i] || {};
      const letter = CUSTOM_DRIVE_LETTERS[i] || `P${i + 1}`;
      const rawLabel = String(row.label ?? '').trim();
      const label = rawLabel || DEFAULT_PARTITION_LABELS[i] || `Vol${i + 1}`;
      if (/[\x00-\x1f\x7f]/.test(label)) {
        return {
          partitions: [],
          fixedGB: 0,
          hasFill: false,
          error: `Nhãn phân vùng ${letter}: chứa ký tự điều khiển không hợp lệ.`,
        };
      }
      if (byteLengthUTF8(label) > MAX_PARTITION_LABEL_BYTES) {
        return {
          partitions: [],
          fixedGB: 0,
          hasFill: false,
          error: `Nhãn phân vùng ${letter}: vượt quá ${MAX_PARTITION_LABEL_BYTES} ký tự.`,
        };
      }
      const fillRemaining = Boolean(row.fill_remaining);
      if (fillRemaining) {
        fillCount++;
        if (fillCount > 1) {
          return {
            partitions: [],
            fixedGB: 0,
            hasFill: false,
            error: 'Chỉ được chọn tối đa 1 phân vùng ở chế độ "Phần còn lại".',
          };
        }
        if (i !== input.length - 1) {
          return {
            partitions: [],
            fixedGB: 0,
            hasFill: false,
            error: `Chế độ "Phần còn lại" chỉ áp dụng cho phân vùng cuối cùng (${CUSTOM_DRIVE_LETTERS[input.length - 1]}:).`,
          };
        }
        partitions.push({ label, size_gb: 0, fill_remaining: true });
      } else {
        const sizeGB = parseInt(row.size_gb, 10);
        if (!Number.isFinite(sizeGB) || sizeGB < 1) {
          return {
            partitions: [],
            fixedGB: 0,
            hasFill: false,
            error: `Dung lượng phân vùng ${letter}: phải từ 1 GiB trở lên.`,
          };
        }
        fixedGB += sizeGB;
        partitions.push({ label, size_gb: sizeGB, fill_remaining: false });
      }
    }

    return { partitions, fixedGB, hasFill: fillCount > 0, error: '' };
  }

  function formatLayoutBrief(layout) {
    const l = layout || {};
    const mode = l.layout_mode || 'split_cd';
    if (mode === 'full_c') return 'Full C:';
    if (mode === 'custom') {
      const parts = Array.isArray(l.custom_partitions) ? l.custom_partitions : [];
      if (parts.length === 0) return 'Tùy chỉnh (chưa đặt)';
      return parts.map((p, idx) => {
        const letter = CUSTOM_DRIVE_LETTERS[idx] || `P${idx + 1}`;
        return p.fill_remaining ? `${letter}: dư` : `${letter}: ${p.size_gb}G`;
      }).join(' • ');
    }
    return `C: ${Number(l.c_size_gb) || 100}G + D: dư`;
  }

  function minRequiredDiskBytes(imageSizeBytes) {
    const imgSize = Number(imageSizeBytes) || 0;
    if (imgSize <= 0) return MIN_SUPPORTED_DISK_BYTES;
    const scaled = Math.floor((imgSize * 5) / 2);
    return scaled < MIN_DYNAMIC_DISK_BYTES ? MIN_DYNAMIC_DISK_BYTES : scaled;
  }

  function assessClientDiskCapacity({ disk, firmware, layout, allowScaleDown, allowRemovableDisk, imageSizeBytes }) {
    const fw = firmware === 'uefi' ? 'uefi' : 'legacy';
    const diskSize = disk ? (Number(disk.size_bytes) || 0) : 0;
    const usableBytes = usableDiskBytes(diskSize, fw);
    const usableGiBVal = usableDiskGiB(diskSize, fw);
    const l = layout || {};
    const mode = l.layout_mode || 'split_cd';
    const out = {
      usableBytes,
      usableGiB: usableGiBVal,
      effectiveLayout: mode,
      segments: [],
      warnings: [],
      blockingError: '',
      blocked: false,
      needsRemovableConfirm: false,
      shortfallGiB: 0,
    };

    if (!disk || !disk.path) {
      out.blockingError = 'Chưa chọn ổ đĩa đích.';
      out.blocked = true;
      return out;
    }

    if (isRemovableDisk(disk) && !allowRemovableDisk) {
      out.needsRemovableConfirm = true;
      out.blockingError = `Ổ đĩa ${disk.path} là thiết bị USB/di động — cần tích xác nhận cho phép ghi đè trước khi duyệt.`;
      out.blocked = true;
      return out;
    }

    const minReq = minRequiredDiskBytes(imageSizeBytes);
    if (diskSize < minReq) {
      out.blockingError = `Ổ đĩa ${disk.path} quá nhỏ (${(diskSize / GIB_BYTES).toFixed(1)} GiB); dung lượng tối thiểu cần ${(minReq / GIB_BYTES).toFixed(0)} GiB.`;
      out.blocked = true;
      return out;
    }

    if (mode === 'custom') {
      const norm = normalizeCustomPartitions(l.custom_partitions);
      if (norm.error) {
        out.blockingError = norm.error;
        out.blocked = true;
        return out;
      }
      const fixedBytes = norm.fixedGB * GIB_BYTES;
      if (norm.hasFill) {
        const minNeeded = fixedBytes + GIB_BYTES;
        if (usableBytes < minNeeded) {
          out.shortfallGiB = Math.round(((minNeeded - usableBytes) / GIB_BYTES) * 10) / 10;
          out.blockingError = `Tổng phân vùng tùy chỉnh cần tối thiểu ${norm.fixedGB + 1} GiB (gồm tối thiểu 1 GiB cho phần còn lại), nhưng ổ ${disk.path} chỉ có ${(usableBytes / GIB_BYTES).toFixed(1)} GiB khả dụng (thiếu ${out.shortfallGiB.toFixed(1)} GiB).`;
          out.blocked = true;
          return out;
        }
      } else if (usableBytes < fixedBytes) {
        out.shortfallGiB = Math.round(((fixedBytes - usableBytes) / GIB_BYTES) * 10) / 10;
        out.blockingError = `Tổng phân vùng tùy chỉnh (${norm.fixedGB} GiB) vượt quá dung lượng khả dụng của ổ ${disk.path} (${(usableBytes / GIB_BYTES).toFixed(1)} GiB, thiếu ${out.shortfallGiB.toFixed(1)} GiB).`;
        out.blocked = true;
        return out;
      }

      out.segments = norm.partitions.map((p, idx) => {
        const szBytes = p.fill_remaining ? Math.max(0, usableBytes - fixedBytes) : p.size_gb * GIB_BYTES;
        return {
          letter: CUSTOM_DRIVE_LETTERS[idx],
          label: p.label,
          sizeBytes: szBytes,
          sizeGiB: Math.round((szBytes / GIB_BYTES) * 10) / 10,
          fillRemaining: p.fill_remaining,
        };
      });

      const imgSize = Number(imageSizeBytes) || 0;
      if (imgSize > 0 && out.segments.length > 0) {
        const cSeg = out.segments[0];
        if (cSeg.sizeBytes < imgSize) {
          out.blockingError = `Phân vùng C: (${cSeg.sizeGiB.toFixed(1)} GiB) nhỏ hơn dung lượng tệp ảnh (${(imgSize / GIB_BYTES).toFixed(1)} GiB).`;
          out.blocked = true;
          return out;
        }
        if (cSeg.sizeBytes < minReq) {
          out.warnings.push(`Phân vùng C: (${cSeg.sizeGiB.toFixed(1)} GiB) khá sát dung lượng giải nén khuyến nghị (>= ${(minReq / GIB_BYTES).toFixed(0)} GiB).`);
        }
      }
      return out;
    }

    const cSizeGB = parseInt(l.c_size_gb, 10) || 100;
    const requestedCBytes = cSizeGB * GIB_BYTES;
    const canScale = Boolean(allowScaleDown) && (diskSize >= MIN_SCALE_DOWN_DISK_BYTES || (Number(imageSizeBytes) > 0 && diskSize >= minReq));

    if (mode === 'full_c') {
      out.effectiveLayout = 'full_c';
      out.segments = [{ letter: 'C', label: 'Windows', sizeBytes: usableBytes, sizeGiB: usableGiBVal, fillRemaining: true }];
      return out;
    }

    // split_cd
    if (usableBytes < requestedCBytes) {
      if (canScale) {
        out.effectiveLayout = 'full_c';
        out.segments = [{ letter: 'C', label: 'Windows', sizeBytes: usableBytes, sizeGiB: usableGiBVal, fillRemaining: true }];
        out.warnings.push(`Ổ ${disk.path} khả dụng (${(usableBytes / GIB_BYTES).toFixed(1)} GiB) nhỏ hơn C: (${cSizeGB} GiB); tự chuyển sang Full C:.`);
        return out;
      }
      out.shortfallGiB = Math.round(((requestedCBytes - usableBytes) / GIB_BYTES) * 10) / 10;
      out.blockingError = `Ổ ${disk.path} chỉ có ${(usableBytes / GIB_BYTES).toFixed(1)} GiB khả dụng, nhỏ hơn C: yêu cầu (${cSizeGB} GiB, thiếu ${out.shortfallGiB.toFixed(1)} GiB) và đang tắt Allow Scale Down.`;
      out.blocked = true;
      return out;
    }

    const remaining = usableBytes - requestedCBytes;
    const notEnoughForD = remaining < MIN_DATA_PART_BYTES || (cSizeGB === 100 && diskSize <= 120_000_000_000 + GIB_BYTES && remaining < 15 * GIB_BYTES);
    if (notEnoughForD) {
      if (canScale) {
        out.effectiveLayout = 'full_c';
        out.segments = [{ letter: 'C', label: 'Windows', sizeBytes: usableBytes, sizeGiB: usableGiBVal, fillRemaining: true }];
        out.warnings.push(`Không đủ dung lượng tách D: (còn ${(remaining / GIB_BYTES).toFixed(1)} GiB); tự chuyển sang Full C:.`);
        return out;
      }
      if (remaining < MIN_DATA_PART_BYTES) {
        out.blockingError = `Ổ ${disk.path} chỉ còn ${(remaining / GIB_BYTES).toFixed(1)} GiB cho ổ D: (tối thiểu 10 GiB); hãy giảm C:, bật Allow Scale Down hoặc chọn Full C:.`;
        out.blocked = true;
        return out;
      }
    }

    out.segments = [
      { letter: 'C', label: 'Windows', sizeBytes: requestedCBytes, sizeGiB: cSizeGB, fillRemaining: false },
      { letter: 'D', label: 'Data', sizeBytes: remaining, sizeGiB: Math.round((remaining / GIB_BYTES) * 10) / 10, fillRemaining: true },
    ];
    return out;
  }

  function formatDiskOptionLabel(disk) {
    if (!disk) return '';
    const rem = isRemovableDisk(disk);
    const media = String(disk.media_type || '').toUpperCase();
    const rawTransport = String(disk.transport || '').toLowerCase();
    const transportMap = { nvme: 'NVMe', sata: 'SATA', scsi: 'SCSI', virtio: 'VirtIO', usb: 'USB' };
    const transport = transportMap[rawTransport] || rawTransport.toUpperCase();
    const tags = [];
    if (rem) tags.push('USB/Di động');
    if (media === 'SSD' || media === 'HDD') tags.push(media);
    if (transport && (!rem || rawTransport !== 'usb')) tags.push(transport);
    const tagStr = tags.length > 0 ? `[${tags.join(' • ')}] ` : '';
    const partTbl = disk.part_table && disk.part_table !== 'unknown' ? ` • ${String(disk.part_table).toUpperCase()}` : '';
    const prefix = rem ? '⚠ ' : '';
    return `${prefix}${disk.path} — ${tagStr}${disk.model || 'Disk'} (${formatGiB(disk.size_bytes)}${partTbl})`;
  }

  function shortenCPUModel(cpuModel) {
    const s = String(cpuModel || '')
      .replace(/\(R\)|\(TM\)|CPU/gi, '')
      .replace(/\s+@\s+[\d.]+\s*[GM]Hz/i, '')
      .replace(/\s+/g, ' ')
      .trim();
    return s.length > 34 ? `${s.slice(0, 33)}…` : s;
  }

  function formatHardwareSummary(reg) {
    const r = reg || {};
    const parts = [];
    if (r.cpu_model) {
      const coreTag = r.cpu_cores && r.cpu_threads
        ? ` (${r.cpu_cores}C/${r.cpu_threads}T)`
        : (r.cpu_threads ? ` (${r.cpu_threads}T)` : '');
      parts.push(`${shortenCPUModel(r.cpu_model)}${coreTag}`);
    }
    if (r.ram_bytes > 0) {
      parts.push(formatRAM(r.ram_bytes));
    }
    if (r.nic && r.nic.speed_mbps > 0) {
      parts.push(`${r.nic.speed_mbps} Mbps`);
    }
    if (Array.isArray(r.gpus) && r.gpus.length > 0) {
      const gpuName = r.gpus[0].name || `${r.gpus[0].vendor_id || ''}:${r.gpus[0].device_id || ''}`;
      if (gpuName && gpuName !== ':') {
        parts.push(gpuName.length > 26 ? `${gpuName.slice(0, 25)}…` : gpuName);
      }
    }
    return parts.join(' • ');
  }

  function formatApproveAllSummary(res) {
    const r = res || {};
    const approved = Number(r.approved || 0);
    const skipped = Number(r.skipped || 0);
    if (skipped > 0) {
      return `Đã duyệt ${approved} máy; bỏ qua ${skipped} máy chưa đạt điều kiện (thiếu dung lượng / ổ USB).`;
    }
    return `Đã duyệt hàng loạt ${approved} máy trạm vào hàng đợi.`;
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
      winagents: tab === 'winagents',
      config: tab === 'config',
      plugins: tab === 'plugins',
      logs: tab === 'all' || tab === 'logs',
      console: tab === 'console',
    };
  }

  const WINAGENT_VALID_ACTIONS = new Set(['run_manifest', 'reboot', 'shutdown', 'uninstall', 'uwf_freeze', 'uwf_unfreeze']);
  const WINAGENT_UWF_BADGES = {
    enabled: { label: 'UWF: Đang đóng băng', cls: 'badge badge-ok' },
    disabled: { label: 'UWF: Đang mở băng', cls: 'badge badge-neutral' },
    not_installed: { label: 'UWF: Chưa bật tính năng', cls: 'badge badge-neutral' },
    pending_enable: { label: 'UWF: Chờ reboot (Đóng băng)', cls: 'badge badge-warn' },
    pending_disable: { label: 'UWF: Chờ reboot (Mở băng)', cls: 'badge badge-warn' },
    unsupported: { label: 'UWF: Không hỗ trợ (Pro/Home)', cls: 'badge badge-neutral' },
  };
  const WINAGENT_VALID_GROUPS = new Set(['drivers', 'apps', 'utilities', 'lan_fix']);

  function extractWinAgentViewModel(a) {
    const rec = (a && typeof a === 'object') ? a : {};
    const reg = (rec.registration && typeof rec.registration === 'object') ? rec.registration : {};
    const id = String(rec.id || reg.id || '');
    const hostname = String(reg.hostname || '');
    const displayName = String(rec.display_name || hostname || id);
    const ip = String(reg.ip || '');
    const rawMac = String(reg.id || id || '');
    const mac = (rawMac && rawMac.toLowerCase() !== hostname.toLowerCase()) ? rawMac : '';
    const model = String(reg.model || '');
    const osVersion = String(reg.os_version || '');
    const arch = String(reg.arch || '');
    const agentVersion = String(reg.agent_version || '');
    const progress = Math.max(0, Math.min(100, Number(rec.progress_percent) || 0));
    return {
      id,
      displayName,
      hostname,
      ip,
      mac,
      model,
      osVersion,
      arch,
      agentVersion,
      progress,
      state: String(rec.state || 'offline'),
      currentStep: String(rec.current_step || ''),
      lastError: String(rec.last_error || ''),
      uwfState: String(reg.uwf_state || ''),
    };
  }

  function summarizeWinAgents(agents) {
    const list = Array.isArray(agents) ? agents : [];
    let online = 0;
    let busy = 0;
    let offline = 0;
    for (const a of list) {
      const st = String((a && a.state) || 'offline');
      if (st === 'online') {
        online += 1;
      } else if (st === 'busy' || st === 'uninstalling') {
        busy += 1;
        online += 1;
      } else {
        offline += 1;
      }
    }
    return { total: list.length, online, busy, offline };
  }

  function normalizeWinAgentCustomSelection(raw) {
    const src = (raw && typeof raw === 'object') ? raw : {};
    const dedup = (arr, ci) => {
      const seen = new Set();
      const out = [];
      for (const item of (Array.isArray(arr) ? arr : [])) {
        const v = String(item || '').trim();
        const k = ci ? v.toLowerCase() : v;
        if (!v || seen.has(k)) continue;
        seen.add(k);
        out.push(v);
      }
      return out;
    };
    const custom = {
      online_drivers: Boolean(src.online_drivers),
      use_config_drivers: Boolean(src.use_config_drivers),
      driver_pack: String(src.driver_pack || '').trim(),
      winget_packages: dedup(src.winget_packages, true),
      scripts: dedup(src.scripts, false),
      include_office365: Boolean(src.include_office365),
      builtin_tasks: dedup(src.builtin_tasks, false),
      lan_fix: Boolean(src.lan_fix),
    };
    const total =
      (custom.online_drivers ? 1 : 0) +
      (custom.use_config_drivers || custom.driver_pack ? 1 : 0) +
      custom.winget_packages.length +
      custom.scripts.length +
      (custom.include_office365 ? 1 : 0) +
      custom.builtin_tasks.length +
      (custom.lan_fix ? 1 : 0);
    return { custom, total };
  }

  function summarizeWinAgentCustomSelection(raw) {
    const { custom, total } = normalizeWinAgentCustomSelection(raw);
    if (total === 0) return { total: 0, label: 'Chưa chọn tính năng nào' };
    const parts = [];
    const appCount = custom.winget_packages.length + custom.scripts.length + (custom.include_office365 ? 1 : 0);
    if (appCount > 0) parts.push(`${appCount} phần mềm/script`);
    if (custom.builtin_tasks.length > 0) parts.push(`${custom.builtin_tasks.length} tiện ích`);
    if (custom.online_drivers || custom.use_config_drivers || custom.driver_pack) parts.push('Driver');
    if (custom.lan_fix) parts.push('Sửa mạng LAN');
    return { total, label: `Đã chọn ${total} mục (${parts.join(', ')})` };
  }

  function buildWinAgentDispatchPayload(selectedIds, action, groups, customSelection) {
    const act = String(action || '').trim();
    if (!WINAGENT_VALID_ACTIONS.has(act)) {
      return { payload: null, error: 'Tác vụ không hợp lệ.' };
    }
    const ids = Array.from(new Set(
      (Array.isArray(selectedIds) ? selectedIds : [])
        .map((id) => String(id || '').trim())
        .filter(Boolean)
    ));
    if (ids.length === 0) {
      return { payload: null, error: 'Vui lòng chọn ít nhất 1 máy Windows.' };
    }
    if (act === 'run_manifest') {
      if (customSelection !== undefined && customSelection !== null) {
        const { custom, total } = normalizeWinAgentCustomSelection(customSelection);
        if (total === 0) {
          return { payload: null, error: 'Vui lòng tích chọn ít nhất 1 tính năng (phần mềm, tiện ích, driver hoặc sửa mạng LAN).' };
        }
        return { payload: { agent_ids: ids, action: act, custom }, error: '' };
      }
      const normalizedGroups = Array.from(new Set(
        (Array.isArray(groups) ? groups : [])
          .map((g) => String(g || '').trim().toLowerCase())
          .filter((g) => WINAGENT_VALID_GROUPS.has(g))
      ));
      if (normalizedGroups.length === 0) {
        return { payload: null, error: 'Vui lòng tích chọn ít nhất 1 nhóm tác vụ (Driver, Phần mềm, Tiện ích hoặc Sửa mạng LAN).' };
      }
      return { payload: { agent_ids: ids, action: act, groups: normalizedGroups }, error: '' };
    }
    return { payload: { agent_ids: ids, action: act }, error: '' };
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
      : cfg.layout_mode === 'custom'
        ? `Tùy chỉnh: ${formatLayoutBrief(cfg)}`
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
      const mcReady = !snap.multicast || Boolean(snap.multicast.available);
      transferValue = 'Multicast (Native Go)';
      transferMeta = mcReady
        ? `Tối thiểu ${cfg.multicast_min_clients || 2} máy • UDP ${cfg.multicast_port_base || 9000}`
        : (snap.multicast && snap.multicast.notes) || 'Multicast chưa sẵn sàng';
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
      if (pi.office365 && pi.office365.enabled) {
        parts.push(`Office (${pi.office365.product_id || 'O365'})`);
      }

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
    if (Boolean(pi.online_drivers) || Boolean(pi.install_win_agent)) return true;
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
    if (pi.office365 && pi.office365.enabled) {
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
      return {
        visible: false,
        active: false,
        text: '',
        metaText: '',
        canStart: false,
        canCancel: false,
        errorText: '',
        topNackClientId: '',
        topNackClientName: '',
        topNackCount: 0,
      };
    }
    if (active) {
      const imgLabel = mc.image_name ? ` (${mc.image_name})` : '';
      const portLabel = mc.port_base ? ` • UDP ${mc.port_base}` : '';
      const metaParts = [];
      if (Number(mc.speed_mbps) > 0) {
        metaParts.push(`Tốc độ: ${Number(mc.speed_mbps).toFixed(1)} MB/s`);
      }
      if (Number(mc.target_bitrate_mbps) > 0) {
        const ceilPart = Number(mc.ceiling_bitrate_mbps) > 0 ? ` / trần ${Math.round(Number(mc.ceiling_bitrate_mbps))} Mbps` : '';
        metaParts.push(`${mc.adaptive_enabled ? 'AIMD' : 'Giới hạn'}: ${Math.round(Number(mc.target_bitrate_mbps))} Mbps${ceilPart}`);
      }
      if (Number(mc.retransmit_rate_pct) > 0 || Number(mc.retransmissions) > 0) {
        metaParts.push(`NACK/Phát lại: ${Number(mc.retransmit_rate_pct || 0).toFixed(1)}% (${Number(mc.retransmissions || 0)})`);
      }
      if (Number(mc.evicted_clients) > 0) {
        metaParts.push(`Đã loại: ${Number(mc.evicted_clients)} máy`);
      }
      const topNackClientId = String(mc.top_nack_client_id || '');
      const topNackClientName = String(mc.top_nack_client_name || topNackClientId || '');
      const topNackCount = Number(mc.top_nack_count || 0);
      if (topNackClientId && topNackCount > 0) {
        metaParts.push(`Nghẽn nhất: ${topNackClientName} (${topNackCount} NACK)`);
      }
      return {
        visible: true,
        active: true,
        text: `Đang phát đợt ${mc.session_id || ''}${imgLabel}${portLabel} — ${activeClients} máy đang nhận${waiting > 0 ? `, ${waiting} máy chờ đợt kế tiếp` : ''}.`,
        metaText: metaParts.join(' • '),
        canStart: false,
        canCancel: true,
        errorText: String(mc.last_error || ''),
        topNackClientId,
        topNackClientName,
        topNackCount,
      };
    }
    let text = `Chế độ Multicast đang bật — đã duyệt ${waiting}/${minClients} máy (tự phát khi đủ ${minClients} máy hoặc bấm "Phát Multicast ngay").`;
    if (!available) {
      text = mc.notes || 'Dịch vụ Multicast chưa sẵn sàng trên máy chủ.';
    } else if (mc.last_error) {
      text = `Lỗi Multicast gần nhất: ${mc.last_error}`;
    }
    return {
      visible: true,
      active: false,
      text,
      metaText: '',
      canStart: available && waiting > 0,
      canCancel: false,
      errorText: String(mc.last_error || ''),
      topNackClientId: '',
      topNackClientName: '',
      topNackCount: 0,
    };
  }

  function formatLinkSpeedShort(speedMbps) {
    const s = Number(speedMbps || 0);
    if (s <= 0) return 'Chưa rõ tốc độ';
    if (s >= 1000 && s % 1000 === 0) return `${s / 1000} Gbps`;
    if (s >= 1000) return `${(s / 1000).toFixed(1)} Gbps`;
    return `${s} Mbps`;
  }

  function formatMulticastProbeBadge(probe) {
    const p = probe || {};
    const status = String(p.status || 'unknown');
    if (status === 'running') {
      return { label: 'Multicast: Đang kiểm tra...', shortLabel: 'Đang kiểm tra...', tone: 'info' };
    }
    if (status === 'good') {
      const loss = Number(p.avg_loss_percent || 0).toFixed(1);
      return { label: `Multicast: Tốt (${loss}% loss)`, shortLabel: 'Hỗ trợ tốt', tone: 'ok' };
    }
    if (status === 'degraded') {
      const loss = Number(p.avg_loss_percent || 0).toFixed(1);
      return { label: `Multicast: Giảm hiệu năng (${loss}% loss)`, shortLabel: 'Giảm hiệu năng', tone: 'warn' };
    }
    if (status === 'unsupported') {
      return { label: 'Multicast: Không hỗ trợ / Lỗi', shortLabel: 'Không hỗ trợ', tone: 'err' };
    }
    return { label: 'Multicast: Chưa đo', shortLabel: 'Chưa đo', tone: 'info' };
  }

  function formatNetworkHealthSummary(network, config) {
    const net = network || {};
    const srv = net.server || {};
    const cfg = config || {};
    const alerts = Array.isArray(net.alerts) ? net.alerts : [];

    const speed = Number(srv.speed_mbps || 0);
    const duplex = String(srv.duplex || '').toLowerCase();
    const ifaceName = srv.interface_name || srv.ip || 'NIC';
    let serverTone = 'info';
    const srvParts = [`NIC máy chủ (${ifaceName})`];
    if (speed > 0) {
      srvParts.push(formatLinkSpeedShort(speed));
      if (speed <= 100) serverTone = 'err';
      else serverTone = 'ok';
    } else {
      srvParts.push('chưa rõ tốc độ');
    }
    if (duplex === 'half') {
      srvParts.push('Half-Duplex');
      serverTone = 'err';
    } else if (duplex === 'full') {
      srvParts.push('Full');
    }
    if (srv.is_wireless) {
      srvParts.push('Wi-Fi');
      if (serverTone !== 'err') serverTone = 'warn';
    }

    const totalMBps = Number(net.total_throughput_mbps || 0);
    const utilPct = Number(net.link_utilization_pct || 0);
    const loadText = utilPct > 0
      ? `Băng thông: ${totalMBps.toFixed(1)} MB/s (${utilPct.toFixed(0)}%)`
      : `Băng thông: ${totalMBps.toFixed(1)} MB/s`;
    let loadTone = 'info';
    if (utilPct >= 85) loadTone = 'warn';
    else if (totalMBps > 0) loadTone = 'ok';

    const autoTuneOn = net.auto_tune_enabled !== undefined
      ? Boolean(net.auto_tune_enabled)
      : (cfg.network_auto_tune !== false);
    let autoTuneText = autoTuneOn ? 'Auto-Tune: Bật' : 'Auto-Tune: Tắt';
    let autoTuneTone = autoTuneOn ? 'ok' : 'info';
    if (net.concurrency_throttled) {
      autoTuneText = `Auto-Tune: Đang giữ slot (${utilPct.toFixed(0)}% NIC)`;
      autoTuneTone = 'warn';
    }

    let errorCount = 0;
    let warnCount = 0;
    let topAlert = null;
    for (const a of alerts) {
      if (!a) continue;
      if (a.severity === 'error') {
        errorCount++;
        if (!topAlert || topAlert.severity !== 'error') topAlert = a;
      } else if (a.severity === 'warn') {
        warnCount++;
        if (!topAlert) topAlert = a;
      }
    }

    return {
      serverText: srvParts.join(' • '),
      serverTone,
      loadText,
      loadTone,
      autoTuneText,
      autoTuneTone,
      multicastProbe: formatMulticastProbeBadge(net.multicast_probe),
      alertCount: errorCount + warnCount,
      errorCount,
      warnCount,
      topAlert,
    };
  }

  function formatClientNetworkSummary(client) {
    const c = client || {};
    const reg = c.registration || {};
    const nic = reg.nic || null;
    const probe = c.network_probe || null;
    const badges = [];

    if (nic) {
      const speed = Number(nic.speed_mbps || 0);
      const duplex = String(nic.duplex || '').toLowerCase();
      if (speed > 0) {
        const speedLabel = formatLinkSpeedShort(speed);
        const duplexSuffix = duplex === 'half' ? ' Half' : '';
        const tone = (speed <= 100 || duplex === 'half') ? 'err' : 'ok';
        badges.push({
          text: `${speedLabel}${duplexSuffix}`,
          tone,
          title: `NIC ${nic.name || ''}${nic.mtu ? ` • MTU ${nic.mtu}` : ''}${nic.driver ? ` • ${nic.driver}` : ''}`,
        });
      } else if (duplex === 'half') {
        badges.push({ text: 'Half-Duplex', tone: 'err', title: 'Chế độ Half-Duplex làm giảm mạnh tốc độ mạng' });
      }
      if (nic.is_wireless) {
        badges.push({ text: 'Wi-Fi', tone: 'warn', title: 'Kết nối Wi-Fi không ổn định cho bung ảnh LAN' });
      }
      const errCount = Number(nic.rx_errors || 0) + Number(nic.tx_errors || 0) + Number(nic.rx_dropped || 0) + Number(nic.tx_dropped || 0);
      if (errCount > 0) {
        badges.push({
          text: `${errCount} lỗi/drop gói`,
          tone: errCount >= 50 ? 'err' : 'warn',
          title: `RX err ${nic.rx_errors || 0}, TX err ${nic.tx_errors || 0}, RX drop ${nic.rx_dropped || 0}, TX drop ${nic.tx_dropped || 0}`,
        });
      }
    }

    let probeText = '';
    if (probe && !probe.error && (Number(probe.throughput_mbps) > 0 || Number(probe.rtt_ms) > 0)) {
      const parts = [];
      if (Number(probe.rtt_ms) > 0) parts.push(`RTT ${Number(probe.rtt_ms).toFixed(1)}ms`);
      if (Number(probe.throughput_mbps) > 0) parts.push(`${Math.round(Number(probe.throughput_mbps))} Mbps`);
      probeText = parts.join(' • ');
      const tone = Number(probe.throughput_mbps) > 0 && Number(probe.throughput_mbps) < 120 ? 'warn' : 'info';
      badges.push({ text: probeText, tone, title: 'Kết quả đo chủ động HTTP từ RAM máy chủ' });
    }

    let bottleneckText = '';
    let bottleneckTone = 'info';
    if (c.bottleneck === 'network') {
      bottleneckText = 'Nghẽn mạng';
      bottleneckTone = 'err';
      badges.push({ text: bottleneckText, tone: bottleneckTone, title: 'Tốc độ bung đang bị giới hạn bởi đường truyền mạng' });
    } else if (c.bottleneck === 'disk') {
      bottleneckText = 'Nghẽn ổ đĩa';
      bottleneckTone = 'warn';
      badges.push({ text: bottleneckText, tone: bottleneckTone, title: 'Đường truyền mạng tốt nhưng tốc độ ghi ổ cứng đích chậm' });
    }

    if (c.multicast_kicked) {
      badges.push({ text: 'Đã loại Multicast', tone: 'err', title: 'Đã tách khỏi đợt Multicast để không làm chậm các máy khác' });
    } else if (c.force_unicast) {
      badges.push({ text: 'Unicast riêng', tone: 'info', title: 'Đang bung riêng qua HTTP/SMB bỏ qua Multicast' });
    }

    return { badges, bottleneckText, bottleneckTone, probeText };
  }

  function defaultOfficeChannelForProduct(productID) {
    switch (String(productID || '').trim()) {
      case 'ProPlus2024Volume':
      case 'Standard2024Volume':
        return 'PerpetualVL2024';
      case 'ProPlus2021Volume':
      case 'Standard2021Volume':
        return 'PerpetualVL2021';
      case 'ProPlus2019Volume':
        return 'PerpetualVL2019';
      default:
        return 'Current';
    }
  }

  function normalizeOffice365Config(raw) {
    if (!raw || typeof raw !== 'object') {
      return { office365: null, error: '' };
    }
    const enabled = Boolean(raw.enabled);
    const product_id = String(raw.product_id || 'O365ProPlusRetail').trim() || 'O365ProPlusRetail';
    const arch = String(raw.arch || '64').trim() === '32' ? '32' : '64';
    const channel = String(raw.channel || '').trim() || defaultOfficeChannelForProduct(product_id);
    const languages = Array.isArray(raw.languages)
      ? raw.languages.map((l) => String(l || '').trim().toLowerCase()).filter(Boolean)
      : [];
    const apps = Array.isArray(raw.apps)
      ? raw.apps.map((a) => String(a || '').trim()).filter(Boolean)
      : [];
    const extra_products = Array.isArray(raw.extra_products)
      ? raw.extra_products.map((e) => String(e || '').trim()).filter(Boolean)
      : [];
    const pid_key = String(raw.pid_key || '').trim().toUpperCase();

    if (enabled) {
      if (languages.length === 0) {
        return { office365: null, error: 'Office 365: vui lòng chọn ít nhất 1 ngôn ngữ.' };
      }
      if (apps.length === 0) {
        return { office365: null, error: 'Office 365: vui lòng chọn ít nhất 1 ứng dụng (Word, Excel...).' };
      }
      if (pid_key && (pid_key.length < 25 || pid_key.length > 35 || !/^[A-Z0-9-]+$/.test(pid_key))) {
        return { office365: null, error: 'Office 365: PIDKey phải gồm 25 ký tự chữ/số (XXXXX-XXXXX-XXXXX-XXXXX-XXXXX).' };
      }
    }

    return {
      office365: {
        enabled,
        product_id,
        extra_products,
        arch,
        channel,
        languages: languages.length > 0 ? languages : ['en-us'],
        apps: apps.length > 0 ? apps : ['Word', 'Excel', 'PowerPoint'],
        shared_computer_licensing: Boolean(raw.shared_computer_licensing),
        remove_msi: raw.remove_msi !== undefined ? Boolean(raw.remove_msi) : true,
        update_enabled: Boolean(raw.update_enabled),
        pin_icons_to_taskbar: Boolean(raw.pin_icons_to_taskbar),
        pid_key,
      },
      error: '',
    };
  }

  function ipv4ToSortableNum(ip) {
    const parts = String(ip || '').trim().split('.');
    if (parts.length !== 4) return Number.MAX_SAFE_INTEGER;
    let n = 0;
    for (let i = 0; i < 4; i += 1) {
      const oct = Number(parts[i]);
      if (!Number.isInteger(oct) || oct < 0 || oct > 255) return Number.MAX_SAFE_INTEGER;
      n = (n * 256) + oct;
    }
    return n;
  }

  function compareIPv4(a, b) {
    return ipv4ToSortableNum(a) - ipv4ToSortableNum(b);
  }

  function lanScanHostNameKey(h) {
    return String((h && (h.known_name || h.hostname)) || '').trim();
  }

  function lanScanHostStatusRank(h) {
    if (!h) return 99;
    if (h.is_server) return 0;
    if (h.firewall_suspected) return 1;
    if (h.known_pxe_state) return 2;
    if (h.ping_ok && h.smb_open) return 3;
    if (h.ping_ok) return 4;
    return 5;
  }

  function filterLANScanHosts(hosts, query, statusFilter = 'all') {
    const list = Array.isArray(hosts) ? hosts : [];
    const q = String(query || '').trim().toLowerCase();
    const sf = String(statusFilter || 'all').trim().toLowerCase();
    return list.filter((h) => {
      if (sf && sf !== 'all') {
        if (sf === 'firewall' && !h.firewall_suspected) return false;
        if (sf === 'ready' && !(h.ping_ok && h.smb_open && !h.is_server && !h.firewall_suspected)) return false;
        if (sf === 'ping_only' && !(h.ping_ok && !h.smb_open && !h.is_server && !h.firewall_suspected)) return false;
        if (sf === 'pxe' && !h.known_pxe_state) return false;
        if (sf === 'unknown' && (h.known_name || h.hostname || h.is_server)) return false;
      }
      if (!q) return true;
      const fields = [h.ip, h.mac, h.hostname, h.known_name, h.known_model, h.known_pxe_state];
      return fields.some((v) => String(v || '').toLowerCase().includes(q));
    });
  }

  function sortLANScanHosts(hosts, sortKey = 'ip', sortDir = 'asc') {
    const list = Array.isArray(hosts) ? hosts.slice() : [];
    const key = String(sortKey || 'ip');
    const mult = sortDir === 'desc' ? -1 : 1;
    list.sort((a, b) => {
      let cmp = 0;
      switch (key) {
        case 'mac': {
          const ma = String(a.mac || '').toLowerCase();
          const mb = String(b.mac || '').toLowerCase();
          if (!ma && mb) return 1;
          if (ma && !mb) return -1;
          cmp = ma.localeCompare(mb);
          break;
        }
        case 'name': {
          const na = lanScanHostNameKey(a);
          const nb = lanScanHostNameKey(b);
          if (!na && nb) return 1;
          if (na && !nb) return -1;
          cmp = na.localeCompare(nb, undefined, { numeric: true, sensitivity: 'base' });
          break;
        }
        case 'ping': {
          const pa = a.ping_ok ? (Number(a.ping_rtt_ms) || 0) : Number.POSITIVE_INFINITY;
          const pb = b.ping_ok ? (Number(b.ping_rtt_ms) || 0) : Number.POSITIVE_INFINITY;
          if (pa === pb) {
            cmp = 0;
          } else if (!Number.isFinite(pa)) {
            return 1;
          } else if (!Number.isFinite(pb)) {
            return -1;
          } else {
            cmp = pa - pb;
          }
          break;
        }
        case 'ports': {
          const ca = (a.smb_open ? 2 : 0) + (a.rdp_open ? 1 : 0);
          const cb = (b.smb_open ? 2 : 0) + (b.rdp_open ? 1 : 0);
          cmp = ca - cb;
          break;
        }
        case 'status': {
          cmp = lanScanHostStatusRank(a) - lanScanHostStatusRank(b);
          break;
        }
        case 'ip':
        default:
          cmp = compareIPv4(a.ip, b.ip);
          break;
      }
      if (cmp !== 0) return cmp * mult;
      return compareIPv4(a.ip, b.ip);
    });
    return list;
  }

  function formatLANScanHostStatus(host) {
    const h = host || {};
    if (h.is_server) {
      return { text: 'Máy chủ LAN Deploy', badgeClass: 'badge badge-standalone' };
    }
    if (h.firewall_suspected) {
      return { text: 'Nghi chặn Firewall', badgeClass: 'badge badge-warn' };
    }
    if (h.known_pxe_state) {
      return { text: `PXE: ${h.known_pxe_state}`, badgeClass: 'badge badge-proxy' };
    }
    if (h.ping_ok && h.smb_open) {
      return { text: 'Sẵn sàng LAN/SMB', badgeClass: 'badge badge-standalone' };
    }
    if (h.ping_ok) {
      return { text: 'Online (Ping OK)', badgeClass: 'badge badge-standalone' };
    }
    return { text: 'Online', badgeClass: 'badge badge-proxy' };
  }

  function buildConfigPayload(formState, snapshot) {
    const snap = snapshot || {};
    const snapCfg = snap.config || {};
    const images = Array.isArray(snap.images) ? snap.images : [];
    const selectedImage = images.find((i) => i.name === formState.image_name);
    const isProxy = snap.dhcp_mode !== 'standalone';
    let customPartitions = [];
    if ((formState.layout_mode || 'split_cd') === 'custom') {
      const cpRes = normalizeCustomPartitions(formState.custom_partitions);
      if (cpRes.error) {
        return { payload: null, error: cpRes.error, errorTab: 'general' };
      }
      customPartitions = cpRes.partitions;
    }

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
    const office365Res = normalizeOffice365Config(formState.pi_office365);
    if (office365Res.error) {
      return { payload: null, error: office365Res.error, errorTab: 'postinstall' };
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
      custom_partitions: customPartitions,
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
      admin_pin: formState.admin_pin ? String(formState.admin_pin).trim() : '',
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
      network_auto_tune: formState.network_auto_tune !== undefined
        ? Boolean(formState.network_auto_tune)
        : (snapCfg.network_auto_tune !== undefined ? Boolean(snapCfg.network_auto_tune) : true),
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
        office365: office365Res.office365 || undefined,
        install_win_agent: Boolean(formState.pi_install_win_agent),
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

  function suggestStandalonePoolForIP(ip) {
    const parts = String(ip || '').trim().split('.');
    if (parts.length !== 4 || parts.some((p) => !/^\d+$/.test(p) || Number(p) < 0 || Number(p) > 255)) {
      return { start: '', end: '' };
    }
    const prefix = `${parts[0]}.${parts[1]}.${parts[2]}`;
    return { start: `${prefix}.100`, end: `${prefix}.200` };
  }

  function formatRuntimeNetworkBadge(rtNet, snapshot) {
    const ip = (rtNet && rtNet.ip) || (snapshot && snapshot.server_ip) || '--';
    const state = (rtNet && rtNet.pxe_state) || ((snapshot && snapshot.pxe_active) ? 'running' : 'disabled');
    if (state === 'running') {
      return { label: `${ip} · PXE Đang chạy`, dotClass: 'dot-on', stateText: 'Đang chạy' };
    }
    if (state === 'standby') {
      return { label: `${ip} · PXE Tạm dừng`, dotClass: 'dot-warn', stateText: 'Tạm dừng (Standby)' };
    }
    if (state === 'error') {
      return { label: `${ip} · PXE Lỗi`, dotClass: 'dot-off', stateText: 'Lỗi khởi chạy' };
    }
    return { label: `${ip} · PXE Tắt`, dotClass: 'dot-muted', stateText: 'Đang tắt' };
  }

  function formatServerUpdateBadge(info) {
    const u = info && typeof info === 'object' ? info : {};
    const ver = String(u.current_version || 'dev');
    const st = String(u.state || 'idle');
    if (u.restart_required || st === 'updated') {
      return { label: 'Cần khởi động lại', dotClass: 'dot-ok', canApply: false, tone: 'ok' };
    }
    if (st === 'updating') {
      return { label: 'Đang cập nhật...', dotClass: 'dot-warn', canApply: false, tone: 'warn' };
    }
    if (st === 'checking') {
      return { label: 'Đang kiểm tra...', dotClass: 'dot-warn', canApply: false, tone: 'warn' };
    }
    if (u.update_available || st === 'available') {
      return { label: 'Có bản cập nhật mới', dotClass: 'dot-warn', canApply: true, tone: 'warn' };
    }
    if (st === 'up_to_date') {
      return { label: `${ver} · Mới nhất`, dotClass: 'dot-ok', canApply: false, tone: 'ok' };
    }
    if (st === 'error') {
      return { label: `${ver} · Lỗi kiểm tra`, dotClass: 'dot-off', canApply: false, tone: 'error' };
    }
    return { label: `${ver} · Kiểm tra cập nhật`, dotClass: 'dot-muted', canApply: false, tone: '' };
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
    extractWinAgentViewModel,
    summarizeWinAgents,
    normalizeWinAgentCustomSelection,
    summarizeWinAgentCustomSelection,
    buildWinAgentDispatchPayload,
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
    formatLinkSpeedShort,
    formatMulticastProbeBadge,
    formatNetworkHealthSummary,
    formatClientNetworkSummary,
    buildConfigPayload,
    normalizeOffice365Config,
    defaultOfficeChannelForProduct,
    compareIPv4,
    filterLANScanHosts,
    sortLANScanHosts,
    formatLANScanHostStatus,
    suggestStandalonePoolForIP,
    formatRuntimeNetworkBadge,
    formatServerUpdateBadge,
    formatLogModalContent,
    createLogModalController,
    appendConsoleEntry,
    filterConsoleEntries,
    formatConsoleEntriesText,
    usableDiskBytes,
    usableDiskGiB,
    formatGiB,
    isRemovableDisk,
    defaultCustomPartitions,
    normalizeCustomPartitions,
    formatLayoutBrief,
    assessClientDiskCapacity,
    formatDiskOptionLabel,
    formatHardwareSummary,
    formatApproveAllSummary,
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
    draftAllowRemovable: Object.create(null),
    detailClientId: '',
    layoutClientId: '',
    lastCustomPartsKey: '',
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
    selectedWinAgentIds: new Set(),
    lastWinAgentCatalogKey: '',
    activeWinAgentPickerTab: 'apps',
    lanScanSortKey: 'ip',
    lanScanSortDir: 'asc',
  };

  const els = {
    serverAddr: document.getElementById('server-addr'),
    dhcpBadge: document.getElementById('dhcp-badge'),
    pxeDot: document.getElementById('pxe-dot'),
    pxeStatus: document.getElementById('pxe-status'),
    btnRuntimeNetBadge: document.getElementById('btn-runtime-net-badge'),
    rtBadgeDot: document.getElementById('rt-badge-dot'),
    rtBadgeText: document.getElementById('rt-badge-text'),
    btnServerUpdatePill: document.getElementById('btn-server-update-pill'),
    updatePillDot: document.getElementById('update-pill-dot'),
    updatePillText: document.getElementById('update-pill-text'),
    serverUpdateModal: document.getElementById('server-update-modal'),
    btnUpdClose: document.getElementById('btn-upd-close'),
    updCurVersion: document.getElementById('upd-cur-version'),
    updCurSha: document.getElementById('upd-cur-sha'),
    updLatestName: document.getElementById('upd-latest-name'),
    updLatestSha: document.getElementById('upd-latest-sha'),
    updAssetInfo: document.getElementById('upd-asset-info'),
    updReleaseLink: document.getElementById('upd-release-link'),
    updReleaseNone: document.getElementById('upd-release-none'),
    updComponentsList: document.getElementById('upd-components-list'),
    updStatusBanner: document.getElementById('upd-status-banner'),
    btnUpdCheck: document.getElementById('btn-upd-check'),
    btnUpdApply: document.getElementById('btn-upd-apply'),
    runtimePxeBanner: document.getElementById('runtime-pxe-banner'),
    runtimePxeBannerTitle: document.getElementById('runtime-pxe-banner-title'),
    runtimePxeBannerMsg: document.getElementById('runtime-pxe-banner-msg'),
    btnRuntimeBannerOpen: document.getElementById('btn-runtime-banner-open'),
    cfgServernetBadge: document.getElementById('cfg-servernet-badge'),
    rtNetStateLabel: document.getElementById('rt-net-state-label'),
    rtNetActiveBind: document.getElementById('rt-net-active-bind'),
    rtNetBootstrapInfo: document.getElementById('rt-net-bootstrap-info'),
    rtNetAlert: document.getElementById('rt-net-alert'),
    rtNetCliNote: document.getElementById('rt-net-cli-note'),
    rtNetNic: document.getElementById('rt-net-nic'),
    btnRtNetRefresh: document.getElementById('btn-rt-net-refresh'),
    rtNetMode: document.getElementById('rt-net-mode'),
    rtNetPoolGroup: document.getElementById('rt-net-pool-group'),
    rtNetPoolStart: document.getElementById('rt-net-pool-start'),
    rtNetPoolEnd: document.getElementById('rt-net-pool-end'),
    rtNetMask: document.getElementById('rt-net-mask'),
    rtNetPxeEnabled: document.getElementById('rt-net-pxe-enabled'),
    btnRtNetApply: document.getElementById('btn-rt-net-apply'),
    rtNetFeedback: document.getElementById('rt-net-feedback'),
    sseDot: document.getElementById('sse-dot'),
    sseStatus: document.getElementById('sse-status'),

    secOverviewSummary: document.getElementById('overview-config-summary'),
    secNetworkHealth: document.getElementById('section-network-health'),
    netServerPill: document.getElementById('net-server-pill'),
    netLoadPill: document.getElementById('net-load-pill'),
    netAutoTunePill: document.getElementById('net-autotune-pill'),
    netMCProbePill: document.getElementById('net-mc-probe-pill'),
    netAlertPill: document.getElementById('net-alert-pill'),
    netAlertStrip: document.getElementById('net-alert-strip'),
    btnNetMCProbe: document.getElementById('btn-net-mc-probe'),
    btnNetDiagOpen: document.getElementById('btn-net-diag-open'),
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
    cfgCSizeGroup: document.getElementById('cfg-csize-group'),
    cfgCSize: document.getElementById('cfg-csize'),
    cfgCustomPartsBox: document.getElementById('cfg-custom-partitions-box'),
    cfgCustomPartsList: document.getElementById('cfg-custom-partitions-list'),
    cfgCustomPartsSummary: document.getElementById('cfg-custom-partitions-summary'),
    btnAddCustomPart: document.getElementById('btn-add-custom-part'),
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
    cfgAdminPIN: document.getElementById('cfg-admin-pin'),
    clientPortal: document.getElementById('client-portal'),
    studioShell: document.getElementById('studio-shell'),
    adminLoginForm: document.getElementById('admin-login-form'),
    adminPinInput: document.getElementById('admin-pin-input'),
    btnAdminLogin: document.getElementById('btn-admin-login'),
    adminLoginError: document.getElementById('admin-login-error'),
    btnAdminLogout: document.getElementById('btn-admin-logout'),
    smbSetupBox: document.getElementById('smb-setup-box'),
    smbSetupCmd: document.getElementById('smb-setup-cmd'),
    btnSMBCopyCmd: document.getElementById('btn-smb-copy-cmd'),

    cfgMCEnabled: document.getElementById('cfg-mc-enabled'),
    btnCfgMCProbe: document.getElementById('btn-cfg-mc-probe'),
    mcStatusBadge: document.getElementById('mc-status-badge'),
    mcNotes: document.getElementById('mc-notes'),
    mcFields: document.getElementById('mc-fields'),
    cfgMCMin: document.getElementById('cfg-mc-min'),
    cfgMCWait: document.getElementById('cfg-mc-wait'),
    cfgMCPort: document.getElementById('cfg-mc-port'),
    cfgMCBitrate: document.getElementById('cfg-mc-bitrate'),
    cfgNetAutoTune: document.getElementById('cfg-net-autotune'),

    multicastBanner: document.getElementById('multicast-banner'),
    multicastBannerBadge: document.getElementById('multicast-banner-badge'),
    multicastBannerText: document.getElementById('multicast-banner-text'),
    multicastBannerMeta: document.getElementById('multicast-banner-meta'),
    btnMulticastStart: document.getElementById('btn-multicast-start'),
    btnMulticastKickTop: document.getElementById('btn-multicast-kick-top'),
    btnMulticastCancel: document.getElementById('btn-multicast-cancel'),

    netDiagModal: document.getElementById('network-diag-modal'),
    netDiagSubtitle: document.getElementById('netdiag-subtitle'),
    btnNetDiagProbeAll: document.getElementById('btn-netdiag-probe-all'),
    btnNetDiagMCProbe: document.getElementById('btn-netdiag-mc-probe'),
    btnNetDiagClose: document.getElementById('btn-netdiag-close'),
    netDiagServerGrid: document.getElementById('netdiag-server-grid'),
    netDiagMCBadge: document.getElementById('netdiag-mc-badge'),
    netDiagMCSummary: document.getElementById('netdiag-mc-summary'),
    netDiagMCRec: document.getElementById('netdiag-mc-rec'),
    netDiagMCTable: document.getElementById('netdiag-mc-table'),
    netDiagAlertsList: document.getElementById('netdiag-alerts-list'),
    netDiagClientsTable: document.getElementById('netdiag-clients-table'),
    btnLANScanOpen: document.getElementById('btn-lan-scan-open'),
    lanScanModal: document.getElementById('lan-scan-modal'),
    lanScanSubtitle: document.getElementById('lanscan-subtitle'),
    btnLANScanRun: document.getElementById('btn-lanscan-run'),
    linkLANScanFix: document.getElementById('link-lanscan-fix'),
    btnLANScanClose: document.getElementById('btn-lanscan-close'),
    lanScanSubnet: document.getElementById('lanscan-subnet'),
    lanScanOnline: document.getElementById('lanscan-online'),
    lanScanKnown: document.getElementById('lanscan-known'),
    lanScanFW: document.getElementById('lanscan-fw'),
    lanScanNote: document.getElementById('lanscan-status-note'),
    lanScanFilter: document.getElementById('lanscan-filter'),
    lanScanStatusFilter: document.getElementById('lanscan-status-filter'),
    lanScanTable: document.getElementById('lanscan-table'),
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
    cfgPiInstallWinAgent: document.getElementById('cfg-pi-install-winagent'),

    secWinAgents: document.getElementById('section-winagents'),
    navWinAgentsCount: document.getElementById('nav-winagents-count'),
    winAgentDiscoveryBadge: document.getElementById('winagent-discovery-badge'),
    btnCopyWinAgentToken: document.getElementById('btn-copy-winagent-token'),
    btnDlWinAgentInstall: document.getElementById('btn-dl-winagent-install'),
    btnDlWinAgentOneshot: document.getElementById('btn-dl-winagent-oneshot'),
    btnDlWinAgentUninstall: document.getElementById('btn-dl-winagent-uninstall'),
    waSelectionSummary: document.getElementById('wa-selection-summary'),
    btnWaClearSelection: document.getElementById('btn-wa-clear-selection'),
    waWingetPresets: document.getElementById('wa-winget-presets'),
    waWingetCustom: document.getElementById('wa-winget-custom'),
    waOptOffice365: document.getElementById('wa-opt-office365'),
    waOffice365Note: document.getElementById('wa-office365-note'),
    waScriptsList: document.getElementById('wa-scripts-list'),
    waBuiltinTasks: document.getElementById('wa-builtin-tasks'),
    waOptOnlineDrivers: document.getElementById('wa-opt-online-drivers'),
    waOptConfigDrivers: document.getElementById('wa-opt-config-drivers'),
    waDriverPack: document.getElementById('wa-driver-pack'),
    waOptLanFix: document.getElementById('wa-opt-lan-fix'),
    winAgentsSelectedCount: document.getElementById('winagents-selected-count'),
    btnWaDispatchRun: document.getElementById('btn-wa-dispatch-run'),
    btnWaDispatchUWFFreeze: document.getElementById('btn-wa-dispatch-uwf-freeze'),
    btnWaDispatchUWFUnfreeze: document.getElementById('btn-wa-dispatch-uwf-unfreeze'),
    btnWaDispatchReboot: document.getElementById('btn-wa-dispatch-reboot'),
    btnWaDispatchShutdown: document.getElementById('btn-wa-dispatch-shutdown'),
    btnWaDispatchUninstall: document.getElementById('btn-wa-dispatch-uninstall'),
    winAgentsFeedback: document.getElementById('winagents-feedback'),
    waSelectAll: document.getElementById('wa-select-all'),
    winAgentsTbody: document.getElementById('winagents-tbody'),
    cfgO365Enabled: document.getElementById('cfg-o365-enabled'),
    o365CacheBadge: document.getElementById('o365-cache-badge'),
    o365StatusText: document.getElementById('o365-status-text'),
    btnO365Download: document.getElementById('btn-o365-download'),
    btnO365SMBShare: document.getElementById('btn-o365-smb-share'),
    linkO365CmdHTTP: document.getElementById('link-o365-cmd-http'),
    linkO365CmdSMB: document.getElementById('link-o365-cmd-smb'),
    linkO365XML: document.getElementById('link-o365-xml'),
    o365Fields: document.getElementById('o365-fields'),
    cfgO365Product: document.getElementById('cfg-o365-product'),
    cfgO365Arch: document.getElementById('cfg-o365-arch'),
    cfgO365Channel: document.getElementById('cfg-o365-channel'),
    cfgO365PIDKey: document.getElementById('cfg-o365-pidkey'),
    cfgO365Apps: document.getElementById('cfg-o365-apps'),
    cfgO365Extras: document.getElementById('cfg-o365-extras'),
    cfgO365Langs: document.getElementById('cfg-o365-langs'),
    cfgO365RemoveMSI: document.getElementById('cfg-o365-remove-msi'),
    cfgO365SCL: document.getElementById('cfg-o365-scl'),
    cfgO365Updates: document.getElementById('cfg-o365-updates'),
    cfgO365Pin: document.getElementById('cfg-o365-pin'),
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

    detailModal: document.getElementById('client-detail-modal'),
    detailModalTitle: document.getElementById('detail-modal-title'),
    detailModalSubtitle: document.getElementById('detail-modal-subtitle'),
    btnDetailClose: document.getElementById('btn-detail-close'),
    identityForm: document.getElementById('identity-form'),
    idLabel: document.getElementById('id-label'),
    idDefaultHostname: document.getElementById('id-default-hostname'),
    idNotes: document.getElementById('id-notes'),
    identityFeedback: document.getElementById('identity-feedback'),
    btnIdentitySave: document.getElementById('btn-identity-save'),
    btnIdentityClear: document.getElementById('btn-identity-clear'),
    detailHwGrid: document.getElementById('detail-hw-grid'),
    detailDisksList: document.getElementById('detail-disks-list'),

    layoutModal: document.getElementById('client-layout-modal'),
    layoutModalTitle: document.getElementById('layout-modal-title'),
    layoutModalDiskMeta: document.getElementById('layout-modal-disk-meta'),
    btnLayoutClose: document.getElementById('btn-layout-close'),
    clientLayoutForm: document.getElementById('client-layout-form'),
    clLayoutMode: document.getElementById('cl-layout-mode'),
    clCSizeGroup: document.getElementById('cl-csize-group'),
    clCSize: document.getElementById('cl-csize'),
    clCustomBox: document.getElementById('cl-custom-box'),
    clCustomList: document.getElementById('cl-custom-list'),
    btnClAddPart: document.getElementById('btn-cl-add-part'),
    clCapacityBadge: document.getElementById('cl-capacity-badge'),
    clCapacityBar: document.getElementById('cl-capacity-bar'),
    clCapacityText: document.getElementById('cl-capacity-text'),
    clLayoutFeedback: document.getElementById('cl-layout-feedback'),
    btnClLayoutReset: document.getElementById('btn-cl-layout-reset'),
    btnClLayoutSave: document.getElementById('btn-cl-layout-save'),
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

  function readCustomPartitionRows(containerEl) {
    if (!containerEl) return [];
    return Array.from(containerEl.querySelectorAll('.custom-part-row')).map((row) => {
      const labelInput = row.querySelector('.custom-part-label');
      const sizeInput = row.querySelector('.custom-part-size');
      const fillInput = row.querySelector('.custom-part-fill');
      const fillRemaining = Boolean(fillInput && fillInput.checked);
      return {
        label: labelInput ? labelInput.value : '',
        size_gb: fillRemaining ? 0 : (parseInt(sizeInput ? sizeInput.value : '0', 10) || 0),
        fill_remaining: fillRemaining,
      };
    });
  }

  function renderCustomPartitionRows(containerEl, specs, addBtnEl) {
    if (!containerEl) return;
    const list = (Array.isArray(specs) && specs.length > 0) ? specs.slice(0, MAX_CUSTOM_PARTITIONS) : defaultCustomPartitions();
    containerEl.textContent = '';

    list.forEach((spec, idx) => {
      const isLast = idx === list.length - 1;
      const letter = CUSTOM_DRIVE_LETTERS[idx] || `P${idx + 1}`;
      const fillChecked = isLast && Boolean(spec.fill_remaining);

      const row = document.createElement('div');
      row.className = 'custom-part-row';

      const pill = document.createElement('span');
      pill.className = 'part-letter-pill';
      pill.textContent = `${letter}:`;

      const labelInput = document.createElement('input');
      labelInput.type = 'text';
      labelInput.className = 'custom-part-label';
      labelInput.maxLength = MAX_PARTITION_LABEL_BYTES;
      labelInput.placeholder = DEFAULT_PARTITION_LABELS[idx] || `Vol${idx + 1}`;
      labelInput.value = spec.label || DEFAULT_PARTITION_LABELS[idx] || '';

      const sizeWrap = document.createElement('div');
      sizeWrap.className = 'part-size-wrap';

      const sizeInput = document.createElement('input');
      sizeInput.type = 'number';
      sizeInput.className = 'custom-part-size';
      sizeInput.min = '1';
      sizeInput.max = '16384';
      sizeInput.disabled = fillChecked;
      sizeInput.placeholder = fillChecked ? 'Còn lại' : 'GiB';
      sizeInput.value = fillChecked ? '' : String(spec.size_gb || (idx === 0 ? 100 : 50));

      const unitSpan = document.createElement('span');
      unitSpan.className = 'muted';
      unitSpan.textContent = 'GiB';

      sizeWrap.appendChild(sizeInput);
      sizeWrap.appendChild(unitSpan);

      row.appendChild(pill);
      row.appendChild(labelInput);
      row.appendChild(sizeWrap);

      if (isLast) {
        const fillLabel = document.createElement('label');
        fillLabel.className = 'checkbox-row part-fill-label';
        const fillCb = document.createElement('input');
        fillCb.type = 'checkbox';
        fillCb.className = 'custom-part-fill';
        fillCb.checked = fillChecked;
        const fillText = document.createElement('span');
        fillText.textContent = 'Phần còn lại';
        fillLabel.appendChild(fillCb);
        fillLabel.appendChild(fillText);
        row.appendChild(fillLabel);
      } else {
        const spacer = document.createElement('span');
        spacer.className = 'muted';
        spacer.textContent = '';
        row.appendChild(spacer);
      }

      if (idx > 0) {
        const rmBtn = document.createElement('button');
        rmBtn.type = 'button';
        rmBtn.className = 'btn btn-ghost btn-sm custom-part-remove';
        rmBtn.textContent = 'Xóa';
        rmBtn.dataset.partIdx = String(idx);
        row.appendChild(rmBtn);
      } else {
        const lockSpan = document.createElement('span');
        lockSpan.className = 'muted';
        lockSpan.textContent = 'OS';
        row.appendChild(lockSpan);
      }

      containerEl.appendChild(row);
    });

    if (addBtnEl) {
      addBtnEl.disabled = list.length >= MAX_CUSTOM_PARTITIONS;
    }
  }

  function addCustomPartitionRow(containerEl, addBtnEl) {
    const current = readCustomPartitionRows(containerEl);
    if (current.length >= MAX_CUSTOM_PARTITIONS) return;
    // Clear fill_remaining on previous last row so only the newly added last row fills remaining
    const next = current.map((p, i) => ({
      label: p.label || DEFAULT_PARTITION_LABELS[i],
      size_gb: p.fill_remaining ? (i === 0 ? 100 : 50) : (p.size_gb || 50),
      fill_remaining: false,
    }));
    const newIdx = next.length;
    next.push({
      label: DEFAULT_PARTITION_LABELS[newIdx] || `Vol${newIdx + 1}`,
      size_gb: 0,
      fill_remaining: true,
    });
    renderCustomPartitionRows(containerEl, next, addBtnEl);
  }

  function removeCustomPartitionRow(containerEl, idx, addBtnEl) {
    const current = readCustomPartitionRows(containerEl);
    if (idx <= 0 || idx >= current.length) return;
    current.splice(idx, 1);
    renderCustomPartitionRows(containerEl, current, addBtnEl);
  }

  function updateGlobalCustomSummary() {
    if (!els.cfgCustomPartsSummary || !els.cfgCustomPartsList) return;
    const rows = readCustomPartitionRows(els.cfgCustomPartsList);
    const norm = normalizeCustomPartitions(rows);
    if (norm.error) {
      els.cfgCustomPartsSummary.textContent = `⚠ ${norm.error}`;
      els.cfgCustomPartsSummary.className = 'help-text error-text';
      return;
    }
    const brief = formatLayoutBrief({ layout_mode: 'custom', custom_partitions: norm.partitions });
    const reqText = norm.hasFill
      ? `Tối thiểu cần ${norm.fixedGB + 1} GiB khả dụng (${norm.fixedGB} GiB cố định + ≥1 GiB phần còn lại)`
      : `Tổng dung lượng cố định: ${norm.fixedGB} GiB`;
    els.cfgCustomPartsSummary.textContent = `${brief} — ${reqText}`;
    els.cfgCustomPartsSummary.className = 'help-text mono';
  }

  function syncLayoutInputs() {
    const mode = els.cfgLayout.value;
    els.cfgCSize.disabled = mode === 'full_c' || mode === 'custom';
    if (els.cfgCSizeGroup) {
      els.cfgCSizeGroup.classList.toggle('hidden', mode === 'custom');
    }
    if (els.cfgCustomPartsBox) {
      const showCustom = mode === 'custom';
      els.cfgCustomPartsBox.classList.toggle('hidden', !showCustom);
      if (showCustom && els.cfgCustomPartsList && els.cfgCustomPartsList.querySelectorAll('.custom-part-row').length === 0) {
        renderCustomPartitionRows(els.cfgCustomPartsList, defaultCustomPartitions(), els.btnAddCustomPart);
      }
      if (showCustom) {
        updateGlobalCustomSummary();
      }
    }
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
      if (els.cfgAdminPIN) els.cfgAdminPIN.value = '';
      if (els.cfgSMBClearPass) els.cfgSMBClearPass.checked = false;

      if (els.cfgMCEnabled) els.cfgMCEnabled.checked = Boolean(c.multicast_enabled);
      if (els.cfgMCMin) els.cfgMCMin.value = c.multicast_min_clients || 2;
      if (els.cfgMCWait) els.cfgMCWait.value = c.multicast_wait_sec || 30;
      if (els.cfgMCPort) els.cfgMCPort.value = c.multicast_port_base || 9000;
      if (els.cfgMCBitrate) els.cfgMCBitrate.value = c.multicast_max_bitrate || '';
      if (els.cfgNetAutoTune) els.cfgNetAutoTune.checked = c.network_auto_tune !== false;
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
        els.mcStatusBadge.textContent = mc.active ? `Đang phát (${mc.session_id || 'wave'})` : 'Tích hợp sẵn (Native Go)';
        els.mcStatusBadge.className = 'badge badge-standalone';
      } else {
        els.mcStatusBadge.textContent = 'Chưa sẵn sàng';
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
      if (els.multicastBannerMeta) {
        els.multicastBannerMeta.textContent = banner.metaText || '';
        els.multicastBannerMeta.classList.toggle('hidden', !banner.metaText);
      }
      if (els.btnMulticastStart) {
        els.btnMulticastStart.classList.toggle('hidden', banner.active);
        els.btnMulticastStart.disabled = !banner.canStart;
      }
      if (els.btnMulticastKickTop) {
        const showKickTop = Boolean(banner.active && banner.topNackClientId && banner.topNackCount > 0);
        els.btnMulticastKickTop.classList.toggle('hidden', !showKickTop);
        if (showKickTop) {
          els.btnMulticastKickTop.dataset.clientId = banner.topNackClientId;
          els.btnMulticastKickTop.textContent = `Loại ${banner.topNackClientName} khỏi đợt`;
        }
      }
      if (els.btnMulticastCancel) {
        els.btnMulticastCancel.classList.toggle('hidden', !banner.canCancel);
      }
    }
  }

  function toneToBadgeClass(tone) {
    if (tone === 'ok') return 'badge-standalone';
    if (tone === 'err') return 'badge-danger';
    if (tone === 'warn') return 'badge-warn';
    return 'badge-proxy';
  }

  function renderNetworkHealth(snap) {
    const net = (snap && snap.network) || {};
    const cfg = (snap && snap.config) || {};
    const summary = formatNetworkHealthSummary(net, cfg);
    const probeRunning = Boolean(net.multicast_probe && net.multicast_probe.status === 'running');

    if (els.netServerPill) {
      els.netServerPill.textContent = summary.serverText;
      els.netServerPill.className = `net-pill net-pill-${summary.serverTone}`;
    }
    if (els.netLoadPill) {
      els.netLoadPill.textContent = summary.loadText;
      els.netLoadPill.className = `net-pill net-pill-${summary.loadTone} mono`;
    }
    if (els.netAutoTunePill) {
      els.netAutoTunePill.textContent = summary.autoTuneText;
      els.netAutoTunePill.className = `net-pill net-pill-${summary.autoTuneTone}`;
      els.netAutoTunePill.title = net.concurrency_throttle_reason || 'Tự động điều chỉnh tốc độ & luồng mạng';
    }
    if (els.netMCProbePill) {
      els.netMCProbePill.textContent = summary.multicastProbe.label;
      els.netMCProbePill.className = `net-pill net-pill-${summary.multicastProbe.tone}`;
    }
    if (els.netAlertPill) {
      els.netAlertPill.classList.toggle('hidden', summary.alertCount === 0);
      els.netAlertPill.textContent = `${summary.alertCount} cảnh báo mạng`;
      els.netAlertPill.className = `net-pill ${summary.errorCount > 0 ? 'net-pill-err' : 'net-pill-warn'}${summary.alertCount === 0 ? ' hidden' : ''}`;
    }
    if (els.netAlertStrip) {
      if (summary.topAlert) {
        const msg = summary.topAlert.suggestion
          ? `${summary.topAlert.message} — ${summary.topAlert.suggestion}`
          : summary.topAlert.message;
        els.netAlertStrip.textContent = `${summary.topAlert.severity === 'error' ? '⛔' : '⚠'} ${msg}`;
        els.netAlertStrip.className = `net-alert-strip${summary.topAlert.severity === 'error' ? ' is-error' : ''}`;
      } else {
        els.netAlertStrip.textContent = '';
        els.netAlertStrip.className = 'net-alert-strip hidden';
      }
    }
    for (const btn of [els.btnNetMCProbe, els.btnCfgMCProbe, els.btnNetDiagMCProbe]) {
      if (btn) {
        btn.disabled = probeRunning;
        btn.textContent = probeRunning ? 'Đang kiểm tra...' : 'Kiểm tra Multicast';
      }
    }
  }

  function renderNetworkDiagModal(snap) {
    if (!els.netDiagModal || els.netDiagModal.classList.contains('hidden')) return;
    const net = (snap && snap.network) || {};
    const srv = net.server || {};
    const cfg = (snap && snap.config) || {};
    const probe = net.multicast_probe || {};
    const alerts = Array.isArray(net.alerts) ? net.alerts : [];
    const clients = Array.isArray(snap && snap.clients) ? snap.clients : [];

    if (els.netDiagServerGrid) {
      els.netDiagServerGrid.textContent = '';
      appendHwSpecItem(els.netDiagServerGrid, 'Card mạng / IP', `${srv.interface_name || '--'} (${srv.ip || '--'})`, true);
      appendHwSpecItem(
        els.netDiagServerGrid,
        'Tốc độ & Duplex',
        `${formatLinkSpeedShort(srv.speed_mbps)}${srv.duplex ? ` • ${String(srv.duplex).toUpperCase()}` : ''}${srv.is_wireless ? ' • Wi-Fi' : ''}`,
        true
      );
      appendHwSpecItem(els.netDiagServerGrid, 'MTU / Driver', `MTU ${srv.mtu || '--'}${srv.driver ? ` • ${srv.driver}` : ''}`, true);
      appendHwSpecItem(
        els.netDiagServerGrid,
        'Lỗi / Mất gói NIC máy chủ',
        `RX err ${srv.rx_errors || 0} / TX err ${srv.tx_errors || 0} • RX drop ${srv.rx_dropped || 0} / TX drop ${srv.tx_dropped || 0}`,
        true
      );
      appendHwSpecItem(
        els.netDiagServerGrid,
        'Băng thông tổng hiện tại',
        `${Number(net.total_throughput_mbps || 0).toFixed(1)} MB/s (${Number(net.link_utilization_pct || 0).toFixed(0)}% NIC)`,
        true
      );
      appendHwSpecItem(
        els.netDiagServerGrid,
        'Auto-Tune Level 2',
        net.concurrency_throttled
          ? `Đang giữ slot — ${net.concurrency_throttle_reason || ''}`
          : (cfg.network_auto_tune !== false ? 'Đang bật (AIMD Multicast + Unicast Throttle)' : 'Đang tắt')
      );
    }

    const probeBadge = formatMulticastProbeBadge(probe);
    if (els.netDiagMCBadge) {
      els.netDiagMCBadge.textContent = probeBadge.shortLabel;
      els.netDiagMCBadge.className = `badge ${toneToBadgeClass(probeBadge.tone)}`;
    }
    if (els.netDiagMCSummary) {
      els.netDiagMCSummary.textContent = probe.summary || 'Bấm "Kiểm tra Multicast" để kiểm tra socket máy chủ và gửi gói thử nghiệm ~1.5 MiB tới các máy trạm đang chờ.';
    }
    if (els.netDiagMCRec) {
      if (probe.recommendation) {
        els.netDiagMCRec.textContent = `Khuyến nghị: ${probe.recommendation}`;
        els.netDiagMCRec.classList.remove('hidden');
      } else {
        els.netDiagMCRec.textContent = '';
        els.netDiagMCRec.classList.add('hidden');
      }
    }
    if (els.netDiagMCTable) {
      els.netDiagMCTable.textContent = '';
      const mcClients = Array.isArray(probe.clients) ? probe.clients : [];
      if (mcClients.length > 0) {
        const table = document.createElement('table');
        table.className = 'netdiag-table';
        const thead = document.createElement('thead');
        const headRow = document.createElement('tr');
        for (const h of ['Máy trạm', 'Link NIC', 'Gói nhận', 'NACK', 'Mất gói', 'Tốc độ', 'Kết quả']) {
          const th = document.createElement('th');
          th.textContent = h;
          headRow.appendChild(th);
        }
        thead.appendChild(headRow);
        table.appendChild(thead);

        const tbody = document.createElement('tbody');
        for (const mc of mcClients) {
          const tr = document.createElement('tr');
          const cells = [
            mc.display_name || mc.client_id,
            mc.link_speed_mbps > 0 ? formatLinkSpeedShort(mc.link_speed_mbps) : '--',
            `${mc.packets_received || 0} / ${mc.packets_sent || 0}`,
            String(mc.nack_chunks || 0),
            `${Number(mc.loss_percent || 0).toFixed(1)}%`,
            Number(mc.throughput_mbps) > 0 ? `${Math.round(Number(mc.throughput_mbps))} Mbps` : '--',
            mc.error ? `Lỗi: ${mc.error}` : (mc.status || '--'),
          ];
          cells.forEach((val, idx) => {
            const td = document.createElement('td');
            if (idx >= 1 && idx <= 5) td.className = 'mono';
            td.textContent = val;
            tr.appendChild(td);
          });
          tbody.appendChild(tr);
        }
        table.appendChild(tbody);
        els.netDiagMCTable.appendChild(table);
      }
    }

    if (els.netDiagAlertsList) {
      els.netDiagAlertsList.textContent = '';
      if (alerts.length === 0) {
        const okDiv = document.createElement('div');
        okDiv.className = 'netdiag-alert-item';
        okDiv.textContent = 'Không có cảnh báo mạng nào. Đường truyền LAN đang ổn định.';
        els.netDiagAlertsList.appendChild(okDiv);
      } else {
        for (const a of alerts) {
          const item = document.createElement('div');
          item.className = `netdiag-alert-item sev-${a.severity === 'error' ? 'error' : (a.severity === 'warn' ? 'warn' : 'info')}`;
          const msgEl = document.createElement('div');
          msgEl.textContent = `${a.severity === 'error' ? '⛔' : '⚠'} ${a.message || ''}`;
          item.appendChild(msgEl);
          if (a.suggestion) {
            const sugEl = document.createElement('div');
            sugEl.className = 'netdiag-alert-suggestion';
            sugEl.textContent = a.suggestion;
            item.appendChild(sugEl);
          }
          els.netDiagAlertsList.appendChild(item);
        }
      }
    }

    if (els.netDiagClientsTable) {
      els.netDiagClientsTable.textContent = '';
      if (clients.length === 0) {
        const empty = document.createElement('span');
        empty.className = 'muted';
        empty.textContent = 'Chưa có máy trạm nào kết nối.';
        els.netDiagClientsTable.appendChild(empty);
      } else {
        const table = document.createElement('table');
        table.className = 'netdiag-table';
        const thead = document.createElement('thead');
        const headRow = document.createElement('tr');
        for (const h of ['Máy trạm', 'NIC / Link', 'Lỗi/Drop', 'Đo HTTP (RAM)', 'Nghẽn', 'Thao tác']) {
          const th = document.createElement('th');
          th.textContent = h;
          headRow.appendChild(th);
        }
        thead.appendChild(headRow);
        table.appendChild(thead);

        const tbody = document.createElement('tbody');
        for (const c of clients) {
          const tr = document.createElement('tr');
          const reg = c.registration || {};
          const nic = reg.nic || {};
          const p = c.network_probe || null;

          const tdName = document.createElement('td');
          tdName.textContent = c.display_name || reg.mac || c.id;
          tr.appendChild(tdName);

          const tdNic = document.createElement('td');
          tdNic.className = 'mono';
          const nicParts = [];
          if (nic.speed_mbps > 0) nicParts.push(formatLinkSpeedShort(nic.speed_mbps));
          if (nic.duplex) nicParts.push(String(nic.duplex).toUpperCase());
          if (nic.is_wireless) nicParts.push('Wi-Fi');
          tdNic.textContent = nicParts.join(' • ') || '--';
          tr.appendChild(tdNic);

          const tdErr = document.createElement('td');
          tdErr.className = 'mono';
          const errs = Number(nic.rx_errors || 0) + Number(nic.tx_errors || 0);
          const drops = Number(nic.rx_dropped || 0) + Number(nic.tx_dropped || 0);
          tdErr.textContent = `${errs} / ${drops}`;
          tr.appendChild(tdErr);

          const tdProbe = document.createElement('td');
          tdProbe.className = 'mono';
          if (p && p.error) {
            tdProbe.textContent = `Lỗi: ${p.error}`;
          } else if (p && (Number(p.throughput_mbps) > 0 || Number(p.rtt_ms) > 0)) {
            tdProbe.textContent = `${Number(p.rtt_ms || 0).toFixed(1)}ms • ${Math.round(Number(p.throughput_mbps || 0))} Mbps`;
          } else {
            tdProbe.textContent = net.active_probe_client_id === c.id ? 'Đang đo...' : '--';
          }
          tr.appendChild(tdProbe);

          const tdBn = document.createElement('td');
          tdBn.textContent = c.bottleneck === 'network' ? 'Mạng' : (c.bottleneck === 'disk' ? 'Ổ đĩa' : '--');
          tr.appendChild(tdBn);

          const tdAct = document.createElement('td');
          if (c.state === 'pending_approval') {
            const btn = document.createElement('button');
            btn.type = 'button';
            btn.className = 'btn btn-outline btn-sm';
            btn.textContent = 'Đo lại';
            btn.addEventListener('click', () => handleClientAction(c.id, 'net-probe', c.display_name || c.id));
            tdAct.appendChild(btn);
          } else {
            tdAct.textContent = STATE_LABELS[c.state] || c.state;
          }
          tr.appendChild(tdAct);

          tbody.appendChild(tr);
        }
        table.appendChild(tbody);
        els.netDiagClientsTable.appendChild(table);
      }
    }
  }

  function openNetworkDiagModal() {
    if (!els.netDiagModal) return;
    els.netDiagModal.classList.remove('hidden');
    if (state.snapshot) renderNetworkDiagModal(state.snapshot);
  }

  function closeNetworkDiagModal() {
    if (!els.netDiagModal) return;
    els.netDiagModal.classList.add('hidden');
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
      els.cfgPiInstallWinAgent,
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
      if (els.cfgPiInstallWinAgent) els.cfgPiInstallWinAgent.checked = Boolean(piCfg.install_win_agent);
    }
    renderOffice365Config(snap);
  }

  function readCheckedValues(container) {
    if (!container) return [];
    return Array.from(container.querySelectorAll('input[type="checkbox"]:checked'))
      .map((el) => String(el.value || '').trim())
      .filter(Boolean);
  }

  function applyCheckedValues(container, values) {
    if (!container) return;
    const set = new Set((values || []).map((v) => String(v || '').trim().toLowerCase()));
    container.querySelectorAll('input[type="checkbox"]').forEach((el) => {
      el.checked = set.has(String(el.value || '').trim().toLowerCase());
    });
  }

  function getEditedOffice365Config() {
    if (!els.cfgO365Enabled) return null;
    return {
      enabled: Boolean(els.cfgO365Enabled.checked),
      product_id: els.cfgO365Product ? els.cfgO365Product.value : 'O365ProPlusRetail',
      extra_products: readCheckedValues(els.cfgO365Extras),
      arch: els.cfgO365Arch ? els.cfgO365Arch.value : '64',
      channel: els.cfgO365Channel ? els.cfgO365Channel.value : 'Current',
      languages: readCheckedValues(els.cfgO365Langs),
      apps: readCheckedValues(els.cfgO365Apps),
      shared_computer_licensing: Boolean(els.cfgO365SCL && els.cfgO365SCL.checked),
      remove_msi: Boolean(els.cfgO365RemoveMSI && els.cfgO365RemoveMSI.checked),
      update_enabled: Boolean(els.cfgO365Updates && els.cfgO365Updates.checked),
      pin_icons_to_taskbar: Boolean(els.cfgO365Pin && els.cfgO365Pin.checked),
      pid_key: els.cfgO365PIDKey ? els.cfgO365PIDKey.value : '',
    };
  }

  function renderOffice365Config(snap) {
    if (!els.cfgO365Enabled) return;
    const st = snap.office365 || {};
    const piCfg = (snap.config && snap.config.post_install) || {};
    const o365 = piCfg.office365 || {};

    if (els.o365CacheBadge) {
      if (st.downloading) {
        els.o365CacheBadge.textContent = `Đang tải (${formatBytes(st.total_bytes || 0)})`;
        els.o365CacheBadge.className = 'badge badge-proxy';
      } else if (st.ready) {
        els.o365CacheBadge.textContent = `Sẵn sàng (${formatBytes(st.total_bytes || 0)}, ${st.file_count || 0} tệp)`;
        els.o365CacheBadge.className = 'badge badge-standalone';
      } else {
        els.o365CacheBadge.textContent = 'Chưa có bộ cài';
        els.o365CacheBadge.className = 'badge badge-warn';
      }
    }

    if (els.o365StatusText) {
      if (st.downloading) {
        els.o365StatusText.textContent = `${st.download_stage || 'Đang tải bộ cài Office...'} (${formatBytes(st.total_bytes || 0)}, ${st.file_count || 0} tệp)`;
      } else if (st.download_error) {
        els.o365StatusText.textContent = `Lỗi tải ODT gần nhất: ${st.download_error}`;
      } else if (st.ready) {
        const smbNote = st.postinstall_smb_url
          ? ` • SMB sẵn sàng (${st.postinstall_smb_url} — 0 GB tạm trên C:)`
          : ' • Chế độ HTTP LAN (có thể bấm "Bật chia sẻ SMB postinstall/" để tiết kiệm ổ C:)';
        els.o365StatusText.textContent = `Bộ cài Office đã sẵn sàng trong postinstall/office365/ (${formatBytes(st.total_bytes || 0)}, ${st.file_count || 0} tệp)${smbNote}.`;
      } else if (st.can_auto_download === false) {
        els.o365StatusText.textContent = 'Máy chủ Linux: hãy chạy ODT trên 1 máy Windows rồi chép thư mục postinstall/office365/ (setup.exe + Office/Data/) vào máy chủ.';
      } else {
        els.o365StatusText.textContent = 'Chọn gói Office, ngôn ngữ, ứng dụng bên dưới rồi bấm "Tải bộ cài Office về máy chủ (ODT)" để tải 1 lần và cài cho cả phòng máy.';
      }
    }

    if (els.btnO365Download) {
      els.btnO365Download.disabled = Boolean(st.downloading || st.can_auto_download === false);
      els.btnO365Download.textContent = st.downloading
        ? 'Đang tải bộ cài Office...'
        : (st.ready ? 'Tải lại / cập nhật bộ cài Office (ODT)' : 'Tải bộ cài Office về máy chủ (ODT)');
    }
    if (els.btnO365SMBShare) {
      els.btnO365SMBShare.disabled = Boolean(st.can_auto_download === false);
      els.btnO365SMBShare.textContent = st.postinstall_smb_url
        ? 'Đã chia sẻ SMB postinstall/ (Tạo lại)'
        : 'Bật chia sẻ SMB postinstall/';
    }
    if (els.linkO365CmdSMB) {
      els.linkO365CmdSMB.classList.toggle('hidden', !st.smb_install_cmd_url);
    }

    if (!state.configDirty) {
      els.cfgO365Enabled.checked = Boolean(o365.enabled);
      if (els.cfgO365Product) els.cfgO365Product.value = o365.product_id || 'O365ProPlusRetail';
      if (els.cfgO365Arch) els.cfgO365Arch.value = o365.arch || '64';
      if (els.cfgO365Channel) els.cfgO365Channel.value = o365.channel || defaultOfficeChannelForProduct(o365.product_id);
      if (els.cfgO365PIDKey) els.cfgO365PIDKey.value = o365.pid_key || '';
      applyCheckedValues(els.cfgO365Apps, (Array.isArray(o365.apps) && o365.apps.length > 0) ? o365.apps : ['Word', 'Excel', 'PowerPoint']);
      applyCheckedValues(els.cfgO365Extras, Array.isArray(o365.extra_products) ? o365.extra_products : []);
      applyCheckedValues(els.cfgO365Langs, (Array.isArray(o365.languages) && o365.languages.length > 0) ? o365.languages : ['en-us']);
      if (els.cfgO365RemoveMSI) els.cfgO365RemoveMSI.checked = o365.remove_msi !== undefined ? Boolean(o365.remove_msi) : true;
      if (els.cfgO365SCL) els.cfgO365SCL.checked = Boolean(o365.shared_computer_licensing);
      if (els.cfgO365Updates) els.cfgO365Updates.checked = Boolean(o365.update_enabled);
      if (els.cfgO365Pin) els.cfgO365Pin.checked = Boolean(o365.pin_icons_to_taskbar);
    }
  }



  function renderLANScanModal(snap) {
    if (!els.lanScanModal) return;
    const rep = (snap && snap.lan_scan) || {};
    const hosts = Array.isArray(rep.hosts) ? rep.hosts : [];

    if (els.lanScanSubnet) els.lanScanSubnet.textContent = rep.subnet || '--';
    if (els.lanScanOnline) els.lanScanOnline.textContent = String(rep.online_count || 0);
    if (els.lanScanKnown) els.lanScanKnown.textContent = String(rep.known_count || 0);
    if (els.lanScanFW) els.lanScanFW.textContent = String(rep.firewall_suspected_count || 0);

    if (els.btnLANScanRun) {
      els.btnLANScanRun.disabled = Boolean(rep.scanning);
      els.btnLANScanRun.textContent = rep.scanning ? 'Đang quét mạng LAN...' : 'Quét toàn mạng LAN';
    }

    if (els.lanScanNote) {
      if (rep.scanning) {
        els.lanScanNote.textContent = 'Đang quét ARP + Ping + SMB/RDP toàn dải mạng nội bộ (~2-4 giây)...';
      } else if (rep.error) {
        els.lanScanNote.textContent = `Lỗi quét mạng LAN: ${rep.error}`;
      } else if (rep.completed_at) {
        const d = new Date(rep.completed_at);
        const ts = Number.isNaN(d.getTime()) ? '' : ` lúc ${d.toTimeString().slice(0, 8)}`;
        els.lanScanNote.textContent = `Đã quét ${rep.scanned_hosts || 0} địa chỉ trong ${rep.subnet || 'LAN'}${ts}. Phát hiện ${rep.online_count || 0} máy online (${rep.firewall_suspected_count || 0} máy nghi chặn Firewall).`;
      }
    }

    if (!els.lanScanTable) return;
    const statusFilterVal = els.lanScanStatusFilter ? els.lanScanStatusFilter.value : 'all';
    const filtered = sortLANScanHosts(
      filterLANScanHosts(hosts, els.lanScanFilter ? els.lanScanFilter.value : '', statusFilterVal),
      state.lanScanSortKey,
      state.lanScanSortDir
    );
    if (filtered.length === 0) {
      const emptyDiv = document.createElement('div');
      emptyDiv.className = 'empty-state';
      emptyDiv.textContent = hosts.length === 0
        ? 'Chưa có dữ liệu quét — bấm "Quét toàn mạng LAN" để bắt đầu.'
        : 'Không có máy nào khớp bộ lọc.';
      els.lanScanTable.replaceChildren(emptyDiv);
      return;
    }

    const table = document.createElement('table');
    table.className = 'data-table compact-table';
    const thead = document.createElement('thead');
    const headRow = document.createElement('tr');
    const cols = [
      { key: 'ip', label: 'IP' },
      { key: 'mac', label: 'MAC' },
      { key: 'name', label: 'Tên máy / Danh bạ' },
      { key: 'ping', label: 'Ping' },
      { key: 'ports', label: 'Cổng LAN' },
      { key: 'status', label: 'Trạng thái' },
    ];
    for (const col of cols) {
      const th = document.createElement('th');
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'th-sort-btn';
      btn.dataset.sortKey = col.key;
      const lbl = document.createElement('span');
      lbl.textContent = col.label;
      btn.appendChild(lbl);
      if (state.lanScanSortKey === col.key) {
        const ind = document.createElement('span');
        ind.className = 'th-sort-ind';
        ind.textContent = state.lanScanSortDir === 'desc' ? '▼' : '▲';
        btn.appendChild(ind);
      }
      btn.addEventListener('click', () => {
        if (state.lanScanSortKey === col.key) {
          state.lanScanSortDir = state.lanScanSortDir === 'asc' ? 'desc' : 'asc';
        } else {
          state.lanScanSortKey = col.key;
          state.lanScanSortDir = 'asc';
        }
        if (state.snapshot) renderLANScanModal(state.snapshot);
      });
      th.appendChild(btn);
      headRow.appendChild(th);
    }
    thead.appendChild(headRow);
    table.appendChild(thead);

    const tbody = document.createElement('tbody');
    for (const h of filtered) {
      const tr = document.createElement('tr');
      const st = formatLANScanHostStatus(h);
      const pingText = h.ping_ok
        ? (h.ping_rtt_ms > 0 ? `${Number(h.ping_rtt_ms).toFixed(1)} ms` : 'OK')
        : 'Chặn / Timeout';
      const ports = [];
      if (h.smb_open) ports.push('SMB 445');
      if (h.rdp_open) ports.push('RDP 3389');
      const portsText = ports.length > 0 ? ports.join(', ') : '--';

      const tdIP = document.createElement('td');
      tdIP.className = 'mono';
      tdIP.textContent = h.ip || '--';
      tr.appendChild(tdIP);

      const tdMAC = document.createElement('td');
      tdMAC.className = 'mono';
      tdMAC.textContent = h.mac || '--';
      tr.appendChild(tdMAC);

      const tdName = document.createElement('td');
      let hasNamePart = false;
      const appendSep = () => {
        if (hasNamePart) tdName.appendChild(document.createTextNode(' · '));
        hasNamePart = true;
      };
      if (h.known_name) {
        appendSep();
        const strong = document.createElement('strong');
        strong.textContent = h.known_name;
        tdName.appendChild(strong);
      }
      if (h.hostname && h.hostname.toLowerCase() !== String(h.known_name || '').toLowerCase()) {
        appendSep();
        const span = document.createElement('span');
        span.className = 'muted mono';
        span.textContent = h.hostname;
        tdName.appendChild(span);
      }
      if (h.known_model) {
        appendSep();
        const span = document.createElement('span');
        span.className = 'muted';
        span.textContent = h.known_model;
        tdName.appendChild(span);
      }
      if (!hasNamePart) {
        const span = document.createElement('span');
        span.className = 'muted';
        span.textContent = '--';
        tdName.appendChild(span);
      }
      tr.appendChild(tdName);

      const tdPing = document.createElement('td');
      tdPing.className = 'tabular-nums';
      tdPing.textContent = pingText;
      tr.appendChild(tdPing);

      const tdPorts = document.createElement('td');
      tdPorts.className = 'mono';
      tdPorts.textContent = portsText;
      tr.appendChild(tdPorts);

      const tdStatus = document.createElement('td');
      const badge = document.createElement('span');
      badge.className = st.badgeClass;
      badge.textContent = st.text;
      tdStatus.appendChild(badge);
      tr.appendChild(tdStatus);

      tbody.appendChild(tr);
    }
    table.appendChild(tbody);
    els.lanScanTable.replaceChildren(table);
  }

  function openLANScanModal() {
    if (!els.lanScanModal) return;
    els.lanScanModal.classList.remove('hidden');
    if (state.snapshot) {
      renderLANScanModal(state.snapshot);
    }
  }

  function closeLANScanModal() {
    if (!els.lanScanModal) return;
    els.lanScanModal.classList.add('hidden');
  }

  async function triggerLANScan() {
    if (els.btnLANScanRun) {
      els.btnLANScanRun.disabled = true;
      els.btnLANScanRun.textContent = 'Đang quét mạng LAN...';
    }
    try {
      await apiRequest('/api/lan/scan', { method: 'POST' });
    } catch (err) {
      if (els.lanScanNote) {
        els.lanScanNote.textContent = err.message || 'Không thể bắt đầu quét mạng LAN.';
      }
      if (els.btnLANScanRun) {
        els.btnLANScanRun.disabled = false;
        els.btnLANScanRun.textContent = 'Quét toàn mạng LAN';
      }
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
      if (els.cfgCustomPartsList) {
        const serverParts = (Array.isArray(c.custom_partitions) && c.custom_partitions.length > 0)
          ? c.custom_partitions
          : defaultCustomPartitions();
        const cpKey = JSON.stringify(serverParts);
        if (cpKey !== state.lastCustomPartsKey) {
          renderCustomPartitionRows(els.cfgCustomPartsList, serverParts, els.btnAddCustomPart);
          state.lastCustomPartsKey = cpKey;
        }
      }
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
    if (els.lanScanModal && !els.lanScanModal.classList.contains('hidden')) { renderLANScanModal(snap); }
    renderRuntimeNetwork(snap);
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
        <span>Multicast (Native Go Built-in)</span>
        <span class="${mc.available ? 'plugin-ok' : 'plugin-miss'}">${mc.available ? 'Tích hợp sẵn' : 'Chưa sẵn sàng'}</span>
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

  function getSelectedImageSizeBytes(snap) {
    const s = snap || state.snapshot || {};
    const cfgImg = s.config && s.config.image_name;
    const images = Array.isArray(s.images) ? s.images : [];
    const found = images.find((i) => i.name === cfgImg);
    return found ? Number(found.size_bytes || 0) : 0;
  }

  function getClientEffectiveLayout(client, snap) {
    const cfg = (snap && snap.config) || {};
    if (client && client.layout_override && client.layout_override.layout_mode) {
      return {
        layout_mode: client.layout_override.layout_mode,
        c_size_gb: client.layout_override.c_size_gb || cfg.c_size_gb || 100,
        custom_partitions: client.layout_override.custom_partitions || [],
        isOverride: true,
      };
    }
    return {
      layout_mode: cfg.layout_mode || 'split_cd',
      c_size_gb: cfg.c_size_gb || 100,
      custom_partitions: cfg.custom_partitions || [],
      isOverride: false,
    };
  }

  function resolveClientSelectedDisk(client) {
    const reg = (client && client.registration) || {};
    const allDisks = Array.isArray(reg.disks) ? reg.disks : [];
    const draftPath = state.draftDisks[client.id];
    const targetPath = draftPath !== undefined ? draftPath : client.target_disk;
    if (targetPath) {
      const matched = allDisks.find((d) => d.path === targetPath);
      if (matched) return matched;
    }
    const firstInternal = allDisks.find((d) => !isRemovableDisk(d));
    return firstInternal || allDisks[0] || null;
  }

  function renderClients(snap) {
    const clients = snap.clients || [];
    syncDMIModelsDatalist(clients);

    for (const c of clients) {
      const prev = state.prevClientStates[c.id];
      const disp = c.display_name || c.assigned_hostname || c.registration.mac || c.id;
      if (!prev) {
        const codeTag = c.short_code ? ` [${c.short_code}]` : '';
        logEvent(`Máy mới kết nối: ${disp}${codeTag} (${c.registration.ip || '?'}) — ${c.registration.model || 'Unknown'}`, 'info');
      } else if (prev !== c.state) {
        const label = STATE_LABELS[c.state] || c.state;
        const lvl = c.state === 'completed' ? 'ok' : c.state === 'failed' ? 'err' : 'info';
        logEvent(`Máy ${disp}: ${STATE_LABELS[prev] || prev} → ${label}`, lvl);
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
    const imageSizeBytes = getSelectedImageSizeBytes(snap);
    const allowScaleDown = Boolean(snap.config && snap.config.allow_scale_down);

    const rowsHTML = clients.map((c) => {
      const reg = c.registration || {};
      const allDisks = Array.isArray(reg.disks) ? reg.disks : [];
      const editable = c.state === 'pending_approval' || c.state === 'failed' || c.state === 'rejected';
      const selectedDiskObj = resolveClientSelectedDisk(c);
      const selectedDiskPath = selectedDiskObj ? selectedDiskObj.path : '';
      const selectedIsRemovable = isRemovableDisk(selectedDiskObj);
      const allowRemovable = state.draftAllowRemovable[c.id] !== undefined
        ? Boolean(state.draftAllowRemovable[c.id])
        : Boolean(c.allow_removable_disk);
      const hostnameVal = state.draftHosts[c.id] ?? c.assigned_hostname ?? c.default_hostname ?? '';

      const effectiveLayout = getClientEffectiveLayout(c, snap);
      const assessment = assessClientDiskCapacity({
        disk: selectedDiskObj,
        firmware: reg.firmware,
        layout: effectiveLayout,
        allowScaleDown,
        allowRemovableDisk: allowRemovable,
        imageSizeBytes,
      });

      const displayName = c.display_name || reg.mac || c.id;
      const shortCodeHTML = c.short_code
        ? `<span class="pairing-badge" title="Mã ghép đôi hiển thị trên màn hình PXE">${escapeHTML(c.short_code)}</span>`
        : '';
      const hwSummary = formatHardwareSummary(reg);
      const secondaryParts = [];
      if (reg.mac && reg.mac !== displayName) secondaryParts.push(reg.mac);
      if (reg.ip) secondaryParts.push(reg.ip);
      const modelSub = reg.model && !displayName.includes(reg.model) ? ` • ${reg.model}` : '';
      const notesHTML = c.machine_notes
        ? `<div class="client-hw-line">Ghi chú: ${escapeHTML(c.machine_notes)}</div>`
        : '';

      const fwIsUEFI = reg.firmware === 'uefi';
      const fwBadge = fwIsUEFI
        ? '<span class="badge badge-uefi">UEFI</span>'
        : '<span class="badge badge-legacy">LEGACY</span>';
      const sbBadge = fwIsUEFI && reg.secure_boot
        ? '<div><span class="badge badge-sb">Secure Boot</span></div>'
        : '';

      let diskHTML = '';
      if (allDisks.length === 0) {
        diskHTML = '<span class="error-text">Không phát hiện thấy ổ cứng nào</span>';
      } else {
        const opts = allDisks
          .map((d) => {
            const sel = d.path === selectedDiskPath ? 'selected' : '';
            return `<option value="${escapeHTML(d.path)}" ${sel}>${escapeHTML(formatDiskOptionLabel(d))}</option>`;
          })
          .join('');
        diskHTML = `<select class="disk-select" data-client-id="${escapeHTML(c.id)}" data-field="disk" ${editable ? '' : 'disabled'}>${opts}</select>`;
      }

      const layoutPillClass = effectiveLayout.isOverride ? 'layout-pill layout-pill-override' : 'layout-pill';
      const layoutBrief = formatLayoutBrief(effectiveLayout);
      const usableMetaHTML = selectedDiskObj
        ? `<span>Khả dụng: <strong class="mono">${assessment.usableGiB.toFixed(1)} GiB</strong></span>`
        : '';
      const layoutBtnHTML = editable
        ? `<button type="button" class="btn btn-ghost btn-sm" data-action="layout" data-client-id="${escapeHTML(c.id)}">${effectiveLayout.isOverride ? 'Sửa chia ổ riêng' : 'Chia ổ riêng'}</button>`
        : '';
      const diskMetaHTML = `
        <div class="disk-cell-meta">
          ${usableMetaHTML}
          <span class="${layoutPillClass}" title="${effectiveLayout.isOverride ? 'Đang dùng bố cục chia ổ riêng cho máy này' : 'Đang dùng bố cục mặc định toàn cục'}">${escapeHTML(layoutBrief)}</span>
          ${layoutBtnHTML}
        </div>
      `;

      const usbBoxHTML = (selectedIsRemovable && editable)
        ? `
          <div class="usb-danger-box">
            <div>⚠ Cảnh báo: <strong>${escapeHTML(selectedDiskPath)}</strong> là ổ USB/thiết bị di động! Toàn bộ dữ liệu sẽ bị xóa sạch.</div>
            <label class="checkbox-row">
              <input type="checkbox" data-client-id="${escapeHTML(c.id)}" data-field="allow-removable" ${allowRemovable ? 'checked' : ''}>
              <span>Tôi xác nhận cho phép ghi đè ổ USB/di động này</span>
            </label>
          </div>
        `
        : '';

      const capacityBlockHTML = (assessment.blocked && !assessment.needsRemovableConfirm)
        ? `<div class="capacity-block-box">⛔ ${escapeHTML(assessment.blockingError)}</div>`
        : (!selectedIsRemovable && selectedDiskObj && !assessment.blocked
          ? ''
          : '');

      const mergedWarnings = [];
      const seenWarn = new Set();
      for (const w of [...(assessment.warnings || []), ...(c.warnings || []), ...(c.network_warnings || [])]) {
        const trimmed = String(w || '').trim();
        if (trimmed && !seenWarn.has(trimmed)) {
          seenWarn.add(trimmed);
          mergedWarnings.push(trimmed);
        }
      }
      const netSummary = formatClientNetworkSummary(c);
      const netBadgesHTML = netSummary.badges.length > 0
        ? `<div class="client-net-row">${netSummary.badges.map((b) => `<span class="net-badge net-badge-${escapeHTML(b.tone || 'info')}" title="${escapeHTML(b.title || '')}">${escapeHTML(b.text)}</span>`).join('')}</div>`
        : '';
      const warnHTML = mergedWarnings.length > 0
        ? `<ul class="warning-list">${mergedWarnings.map((w) => `<li class="warning-item">⚠ ${escapeHTML(w)}</li>`).join('')}</ul>`
        : '';

      const queueTag = c.state === 'queued' && c.queue_position > 0 ? ` (#${c.queue_position})` : '';
      const stateLabel = `${STATE_LABELS[c.state] || c.state}${queueTag}`;
      const pct = Math.max(0, Math.min(100, Number(c.progress_percent || 0)));
      const speedText = c.speed_mbps > 0 ? `${c.speed_mbps.toFixed(1)} MB/s` : '';
      const barClass = c.state === 'completed' ? 'done' : c.state === 'failed' ? 'fail' : '';

      const actionButtons = [];
      if (editable) {
        const approveDisabled = allDisks.length === 0 || assessment.blocked;
        const approveTitle = approveDisabled ? (assessment.blockingError || 'Không đủ điều kiện duyệt') : 'Duyệt máy vào hàng đợi bung ảnh';
        actionButtons.push(
          `<button class="btn btn-success btn-sm" data-action="approve" data-client-id="${escapeHTML(c.id)}" ${approveDisabled ? 'disabled' : ''} title="${escapeHTML(approveTitle)}">Duyệt</button>`
        );
      }
      actionButtons.push(
        `<button class="btn btn-outline btn-sm" data-action="detail" data-client-id="${escapeHTML(c.id)}">Chi tiết</button>`
      );
      if (c.state === 'pending_approval') {
        actionButtons.push(
          `<button class="btn btn-ghost btn-sm" data-action="net-probe" data-client-id="${escapeHTML(c.id)}" title="Đo RTT &amp; tốc độ HTTP từ RAM">Đo mạng</button>`
        );
        actionButtons.push(
          `<button class="btn btn-ghost btn-sm" data-action="reject" data-client-id="${escapeHTML(c.id)}">Từ chối</button>`
        );
      }
      if (c.state === 'deploying' && snap.multicast && snap.multicast.active && !c.force_unicast) {
        actionButtons.push(
          `<button class="btn btn-warn btn-sm" data-action="multicast-kick" data-client-id="${escapeHTML(c.id)}" title="Loại máy chậm khỏi đợt Multicast để các máy khác tiếp tục nhanh">Loại khỏi đợt</button>`
        );
      }
      if (c.state === 'failed' && (c.multicast_kicked || Boolean(snap.config && snap.config.multicast_enabled))) {
        const retryDisabled = allDisks.length === 0 || assessment.blocked;
        actionButtons.push(
          `<button class="btn btn-primary btn-sm" data-action="retry-unicast" data-client-id="${escapeHTML(c.id)}" ${retryDisabled ? 'disabled' : ''} title="Bung lại riêng máy này qua Unicast (HTTP/SMB), không chờ Multicast">Bung lại qua Unicast</button>`
        );
      }
      if (c.state === 'queued' || c.state === 'deploying' || c.state === 'post_deploy' || c.state === 'post_install') {
        actionButtons.push(
          `<button class="btn btn-danger btn-sm" data-action="cancel" data-client-id="${escapeHTML(c.id)}">Hủy</button>`
        );
      }
      if (c.has_postinstall_log) {
        actionButtons.push(
          `<button class="btn btn-outline btn-sm" data-action="view-log" data-client-id="${escapeHTML(c.id)}" data-client-label="${escapeHTML(displayName)}">Xem log</button>`
        );
      }

      return `
        <tr>
          <td>
            <div class="client-title-row">
              <span class="client-name">${escapeHTML(displayName)}</span>
              ${shortCodeHTML}
            </div>
            <div class="client-meta mono">${escapeHTML(secondaryParts.join(' • ') || '--')}${escapeHTML(modelSub)}</div>
            ${hwSummary ? `<div class="client-hw-line">${escapeHTML(hwSummary)}</div>` : ''}
            ${netBadgesHTML}
            ${notesHTML}
          </td>
          <td>
            ${fwBadge}
            ${sbBadge}
          </td>
          <td>
            ${diskHTML}
            ${diskMetaHTML}
            ${usbBoxHTML}
            ${capacityBlockHTML}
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

  function findClientById(clientId) {
    const clients = (state.snapshot && state.snapshot.clients) || [];
    return clients.find((c) => c.id === clientId) || null;
  }

  function appendHwSpecItem(container, label, value, isMono = false) {
    const item = document.createElement('div');
    item.className = 'hw-spec-item';
    const lbl = document.createElement('span');
    lbl.className = 'hw-spec-label';
    lbl.textContent = label;
    const val = document.createElement('span');
    val.className = isMono ? 'hw-spec-val mono' : 'hw-spec-val';
    val.textContent = value || '--';
    item.appendChild(lbl);
    item.appendChild(val);
    container.appendChild(item);
  }

  function openClientDetailModal(clientId) {
    const c = findClientById(clientId);
    if (!c || !els.detailModal) return;
    state.detailClientId = clientId;
    const reg = c.registration || {};

    if (els.detailModalTitle) {
      els.detailModalTitle.textContent = `Chi tiết máy — ${c.display_name || reg.mac || c.id}`;
    }
    if (els.detailModalSubtitle) {
      const subParts = [reg.mac || c.id, reg.ip || '--'];
      if (c.short_code) subParts.push(`Mã ghép: ${c.short_code}`);
      els.detailModalSubtitle.textContent = subParts.join(' • ');
    }

    if (els.idLabel) els.idLabel.value = c.machine_label || '';
    if (els.idDefaultHostname) els.idDefaultHostname.value = c.default_hostname || '';
    if (els.idNotes) els.idNotes.value = c.machine_notes || '';
    if (els.identityFeedback) {
      els.identityFeedback.textContent = '';
      els.identityFeedback.className = 'feedback-text';
    }

    if (els.detailHwGrid) {
      els.detailHwGrid.textContent = '';
      const modelFull = [reg.vendor, reg.model].filter(Boolean).join(' ') || '--';
      const cpuFull = reg.cpu_model
        ? `${reg.cpu_model}${reg.cpu_cores || reg.cpu_threads ? ` (${reg.cpu_cores || '?'} nhân / ${reg.cpu_threads || '?'} luồng)` : ''}`
        : '--';
      const gpuFull = Array.isArray(reg.gpus) && reg.gpus.length > 0
        ? reg.gpus.map((g) => g.name || `PCI ${g.vendor_id || ''}:${g.device_id || ''}`).join('; ')
        : '--';
      const boardFull = [reg.board_vendor, reg.board_name].filter(Boolean).join(' ') || '--';
      const nicFull = reg.nic
        ? [
          reg.nic.name,
          reg.nic.speed_mbps > 0 ? `${reg.nic.speed_mbps} Mbps` : '',
          reg.nic.duplex ? String(reg.nic.duplex).toUpperCase() : '',
          reg.nic.mtu > 0 ? `MTU ${reg.nic.mtu}` : '',
          reg.nic.is_wireless ? 'Wi-Fi' : '',
          reg.nic.driver ? `driver: ${reg.nic.driver}` : '',
          (reg.nic.rx_errors || reg.nic.tx_errors || reg.nic.rx_dropped || reg.nic.tx_dropped)
            ? `err:${(reg.nic.rx_errors || 0) + (reg.nic.tx_errors || 0)} drop:${(reg.nic.rx_dropped || 0) + (reg.nic.tx_dropped || 0)}`
            : '',
        ].filter(Boolean).join(' • ')
        : '--';
      const fwFull = `${String(reg.firmware || 'legacy').toUpperCase()}${reg.firmware === 'uefi' ? (reg.secure_boot ? ' (Secure Boot: Bật)' : ' (Secure Boot: Tắt)') : ''}`;

      appendHwSpecItem(els.detailHwGrid, 'Hãng / Model', modelFull);
      appendHwSpecItem(els.detailHwGrid, 'CPU', cpuFull);
      appendHwSpecItem(els.detailHwGrid, 'RAM', formatRAM(reg.ram_bytes));
      appendHwSpecItem(els.detailHwGrid, 'Card đồ họa (GPU)', gpuFull);
      appendHwSpecItem(els.detailHwGrid, 'Mainboard', boardFull);
      appendHwSpecItem(els.detailHwGrid, 'BIOS', reg.bios_version || '--', true);
      appendHwSpecItem(els.detailHwGrid, 'Serial Number', reg.serial || '--', true);
      appendHwSpecItem(els.detailHwGrid, 'Asset Tag (DMI)', reg.asset_tag || '--', true);
      appendHwSpecItem(els.detailHwGrid, 'Tên Windows hiện tại (tự dò)', reg.existing_hostname || '(Không phát hiện)', true);
      appendHwSpecItem(els.detailHwGrid, 'Card mạng (NIC)', nicFull, true);
      if (c.network_probe && !c.network_probe.error) {
        appendHwSpecItem(
          els.detailHwGrid,
          'Đo đường truyền HTTP (RAM)',
          `RTT ${Number(c.network_probe.rtt_ms || 0).toFixed(1)} ms • ${Math.round(Number(c.network_probe.throughput_mbps || 0))} Mbps`,
          true
        );
      }
      appendHwSpecItem(els.detailHwGrid, 'Firmware / Boot', fwFull);
      appendHwSpecItem(els.detailHwGrid, 'Kiến trúc / SMB (CIFS)', `${reg.arch || 'amd64'} • ${reg.cifs_supported ? 'Hỗ trợ CIFS' : 'Chỉ HTTP'}`);
    }

    if (els.detailDisksList) {
      els.detailDisksList.textContent = '';
      const disks = Array.isArray(reg.disks) ? reg.disks : [];
      if (disks.length === 0) {
        const empty = document.createElement('span');
        empty.className = 'muted';
        empty.textContent = 'Không phát hiện thấy ổ đĩa nào.';
        els.detailDisksList.appendChild(empty);
      } else {
        for (const d of disks) {
          const card = document.createElement('div');
          card.className = 'detail-disk-card';

          const head = document.createElement('div');
          head.className = 'detail-disk-head';

          const title = document.createElement('strong');
          title.className = 'mono';
          title.textContent = `${d.path} — ${d.model || 'Unknown Disk'}`;

          const badgesWrap = document.createElement('div');
          badgesWrap.className = 'action-btns';

          const capBadge = document.createElement('span');
          capBadge.className = 'badge badge-standalone';
          capBadge.textContent = `${formatGiB(d.size_bytes)} (Khả dụng: ${usableDiskGiB(d.size_bytes, reg.firmware).toFixed(1)} GiB)`;
          badgesWrap.appendChild(capBadge);

          if (d.media_type && d.media_type !== 'unknown') {
            const mediaBadge = document.createElement('span');
            mediaBadge.className = 'badge badge-uefi';
            mediaBadge.textContent = String(d.media_type).toUpperCase();
            badgesWrap.appendChild(mediaBadge);
          }

          if (isRemovableDisk(d)) {
            const usbBadge = document.createElement('span');
            usbBadge.className = 'badge badge-proxy';
            usbBadge.textContent = 'USB / Di động';
            badgesWrap.appendChild(usbBadge);
          }

          head.appendChild(title);
          head.appendChild(badgesWrap);
          card.appendChild(head);

          const meta = document.createElement('div');
          meta.className = 'client-meta mono';
          meta.textContent = [
            `Giao tiếp: ${String(d.transport || 'unknown').toUpperCase()}`,
            `Bảng phân vùng: ${String(d.part_table || 'unknown').toUpperCase()}`,
            d.serial ? `S/N: ${d.serial}` : '',
          ].filter(Boolean).join(' • ');
          card.appendChild(meta);

          const partsWrap = document.createElement('div');
          partsWrap.className = 'detail-disk-parts';
          const parts = Array.isArray(d.partitions) ? d.partitions : [];
          if (parts.length === 0) {
            const none = document.createElement('span');
            none.className = 'muted';
            none.textContent = 'Chưa có phân vùng nào trên ổ đĩa này.';
            partsWrap.appendChild(none);
          } else {
            for (const p of parts) {
              const chip = document.createElement('span');
              chip.className = 'chip';
              const fsPart = p.fs_type ? ` ${p.fs_type.toUpperCase()}` : '';
              const lblPart = p.label ? ` "${p.label}"` : '';
              chip.textContent = `${p.path} (${formatGiB(p.size_bytes)}${fsPart}${lblPart})`;
              partsWrap.appendChild(chip);
            }
          }
          card.appendChild(partsWrap);
          els.detailDisksList.appendChild(card);
        }
      }
    }

    els.detailModal.classList.remove('hidden');
  }

  function closeClientDetailModal() {
    state.detailClientId = '';
    if (els.detailModal) els.detailModal.classList.add('hidden');
  }

  async function saveClientIdentity(clearAll = false) {
    const clientId = state.detailClientId;
    if (!clientId) return;
    const payload = clearAll
      ? { label: '', default_hostname: '', notes: '' }
      : {
        label: els.idLabel ? els.idLabel.value.trim() : '',
        default_hostname: els.idDefaultHostname ? els.idDefaultHostname.value.trim() : '',
        notes: els.idNotes ? els.idNotes.value.trim() : '',
      };

    if (els.btnIdentitySave) els.btnIdentitySave.disabled = true;
    if (els.identityFeedback) {
      els.identityFeedback.textContent = 'Đang lưu...';
      els.identityFeedback.className = 'feedback-text';
    }
    try {
      const updated = await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/identity`, {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      if (clearAll) {
        if (els.idLabel) els.idLabel.value = '';
        if (els.idDefaultHostname) els.idDefaultHostname.value = '';
        if (els.idNotes) els.idNotes.value = '';
      }
      await refreshSnapshot();
      if (els.detailModalTitle && updated) {
        els.detailModalTitle.textContent = `Chi tiết máy — ${updated.display_name || clientId}`;
      }
      if (els.identityFeedback) {
        els.identityFeedback.textContent = clearAll ? 'Đã xóa định danh đã lưu.' : 'Đã lưu định danh vào machines.json!';
        els.identityFeedback.className = 'feedback-text ok';
      }
      logEvent(clearAll ? `Đã xóa định danh máy ${clientId}.` : `Đã cập nhật tên máy ${updated.display_name || clientId}.`, 'ok');
    } catch (err) {
      if (els.identityFeedback) {
        els.identityFeedback.textContent = err.message;
        els.identityFeedback.className = 'feedback-text error';
      }
    } finally {
      if (els.btnIdentitySave) els.btnIdentitySave.disabled = false;
    }
  }

  function syncClientLayoutModalUI() {
    const c = findClientById(state.layoutClientId);
    if (!c || !els.clLayoutMode) return;
    const reg = c.registration || {};
    const selectedDiskObj = resolveClientSelectedDisk(c);
    const mode = els.clLayoutMode.value;

    if (els.clCSizeGroup) els.clCSizeGroup.classList.toggle('hidden', mode !== 'split_cd');
    if (els.clCustomBox) {
      els.clCustomBox.classList.toggle('hidden', mode !== 'custom');
      if (mode === 'custom' && els.clCustomList && els.clCustomList.querySelectorAll('.custom-part-row').length === 0) {
        renderCustomPartitionRows(els.clCustomList, defaultCustomPartitions(), els.btnClAddPart);
      }
    }

    const snapCfg = (state.snapshot && state.snapshot.config) || {};
    let candidateLayout;
    if (mode === 'global') {
      candidateLayout = {
        layout_mode: snapCfg.layout_mode || 'split_cd',
        c_size_gb: snapCfg.c_size_gb || 100,
        custom_partitions: snapCfg.custom_partitions || [],
      };
    } else if (mode === 'custom') {
      candidateLayout = {
        layout_mode: 'custom',
        custom_partitions: readCustomPartitionRows(els.clCustomList),
      };
    } else {
      candidateLayout = {
        layout_mode: mode,
        c_size_gb: parseInt(els.clCSize ? els.clCSize.value : '100', 10) || 100,
      };
    }

    // Evaluate capacity regardless of removable lock inside the partition planner modal
    const assessment = assessClientDiskCapacity({
      disk: selectedDiskObj,
      firmware: reg.firmware,
      layout: candidateLayout,
      allowScaleDown: Boolean(snapCfg.allow_scale_down),
      allowRemovableDisk: true,
      imageSizeBytes: getSelectedImageSizeBytes(state.snapshot),
    });

    if (els.clCapacityBadge) {
      els.clCapacityBadge.textContent = assessment.blocked ? 'Vượt dung lượng / Lỗi' : 'Hợp lệ';
      els.clCapacityBadge.className = assessment.blocked ? 'badge badge-proxy' : 'badge badge-standalone';
    }

    if (els.clCapacityBar) {
      els.clCapacityBar.textContent = '';
      if (assessment.blocked) {
        const seg = document.createElement('div');
        seg.className = 'capacity-seg capacity-seg-over';
        seg.style.width = '100%';
        els.clCapacityBar.appendChild(seg);
      } else if (assessment.usableBytes > 0) {
        assessment.segments.forEach((s, idx) => {
          const pct = Math.max(2, Math.min(100, (s.sizeBytes / assessment.usableBytes) * 100));
          const seg = document.createElement('div');
          seg.className = `capacity-seg capacity-seg-${idx % 4}`;
          seg.style.width = `${pct.toFixed(1)}%`;
          seg.title = `${s.letter}: ${s.label} (${s.sizeGiB.toFixed(1)} GiB)`;
          els.clCapacityBar.appendChild(seg);
        });
      }
    }

    if (els.clCapacityText) {
      if (assessment.blocked) {
        els.clCapacityText.textContent = `⛔ ${assessment.blockingError}`;
        els.clCapacityText.className = 'capacity-meter-text error-text';
      } else {
        const segText = assessment.segments
          .map((s) => `${s.letter}: ${s.label} (${s.sizeGiB.toFixed(1)} GiB)`)
          .join(' • ');
        const warnText = assessment.warnings.length > 0 ? ` — ⚠ ${assessment.warnings.join(' ')}` : '';
        els.clCapacityText.textContent = `Khả dụng: ${assessment.usableGiB.toFixed(1)} GiB → ${segText}${warnText}`;
        els.clCapacityText.className = 'capacity-meter-text capacity-ok-text';
      }
    }

    if (els.btnClLayoutSave) {
      // Always allow saving 'global' reset; block saving invalid/overflow per-client override
      els.btnClLayoutSave.disabled = mode !== 'global' && assessment.blocked;
    }
  }

  function openClientLayoutModal(clientId) {
    const c = findClientById(clientId);
    if (!c || !els.layoutModal) return;
    state.layoutClientId = clientId;
    const reg = c.registration || {};
    const selectedDiskObj = resolveClientSelectedDisk(c);
    const snapCfg = (state.snapshot && state.snapshot.config) || {};

    if (els.layoutModalTitle) {
      els.layoutModalTitle.textContent = `Chia ổ riêng — ${c.display_name || reg.mac || c.id}`;
    }
    if (els.layoutModalDiskMeta) {
      els.layoutModalDiskMeta.textContent = selectedDiskObj
        ? `${selectedDiskObj.path} • ${selectedDiskObj.model || 'Disk'} • Khả dụng: ${usableDiskGiB(selectedDiskObj.size_bytes, reg.firmware).toFixed(1)} GiB (${String(reg.firmware || 'legacy').toUpperCase()})`
        : 'Chưa phát hiện ổ cứng đích';
    }
    if (els.clLayoutFeedback) {
      els.clLayoutFeedback.textContent = '';
      els.clLayoutFeedback.className = 'feedback-text';
    }

    if (c.layout_override && c.layout_override.layout_mode) {
      els.clLayoutMode.value = c.layout_override.layout_mode;
      if (els.clCSize) els.clCSize.value = c.layout_override.c_size_gb || snapCfg.c_size_gb || 100;
      if (c.layout_override.layout_mode === 'custom') {
        renderCustomPartitionRows(els.clCustomList, c.layout_override.custom_partitions, els.btnClAddPart);
      }
    } else {
      els.clLayoutMode.value = 'global';
      if (els.clCSize) els.clCSize.value = snapCfg.c_size_gb || 100;
      const seedParts = (Array.isArray(snapCfg.custom_partitions) && snapCfg.custom_partitions.length > 0)
        ? snapCfg.custom_partitions
        : defaultCustomPartitions();
      renderCustomPartitionRows(els.clCustomList, seedParts, els.btnClAddPart);
    }

    syncClientLayoutModalUI();
    els.layoutModal.classList.remove('hidden');
  }

  function closeClientLayoutModal() {
    state.layoutClientId = '';
    if (els.layoutModal) els.layoutModal.classList.add('hidden');
  }

  async function saveClientLayoutOverride(forceGlobal = false) {
    const clientId = state.layoutClientId;
    if (!clientId) return;
    const mode = forceGlobal ? 'global' : (els.clLayoutMode ? els.clLayoutMode.value : 'global');
    let overridePayload = null;
    if (mode === 'split_cd' || mode === 'full_c') {
      overridePayload = {
        layout_mode: mode,
        c_size_gb: mode === 'split_cd' ? (parseInt(els.clCSize ? els.clCSize.value : '100', 10) || 100) : 0,
      };
    } else if (mode === 'custom') {
      const norm = normalizeCustomPartitions(readCustomPartitionRows(els.clCustomList));
      if (norm.error) {
        if (els.clLayoutFeedback) {
          els.clLayoutFeedback.textContent = norm.error;
          els.clLayoutFeedback.className = 'feedback-text error';
        }
        return;
      }
      overridePayload = {
        layout_mode: 'custom',
        custom_partitions: norm.partitions,
      };
    }

    if (els.btnClLayoutSave) els.btnClLayoutSave.disabled = true;
    try {
      await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/layout`, {
        method: 'POST',
        body: JSON.stringify({ layout_override: overridePayload }),
      });
      await refreshSnapshot();
      logEvent(
        overridePayload
          ? `Đã áp dụng bố cục chia ổ riêng (${formatLayoutBrief(overridePayload)}) cho máy ${clientId}.`
          : `Đã đưa máy ${clientId} về bố cục chia ổ mặc định toàn cục.`,
        'ok'
      );
      closeClientLayoutModal();
    } catch (err) {
      if (els.clLayoutFeedback) {
        els.clLayoutFeedback.textContent = err.message;
        els.clLayoutFeedback.className = 'feedback-text error';
      }
    } finally {
      if (els.btnClLayoutSave) els.btnClLayoutSave.disabled = false;
    }
  }

  const WINAGENT_STATE_LABELS = {
    online: 'Online (Sẵn sàng)',
    busy: 'Đang chạy tác vụ',
    uninstalling: 'Đang gỡ Agent',
    offline: 'Offline',
  };

  function getWinAgentCustomSelection() {
    const presetWinget = els.waWingetPresets
      ? Array.from(els.waWingetPresets.querySelectorAll('input[type="checkbox"]:checked')).map((el) => el.value)
      : [];
    const customWingetRaw = els.waWingetCustom ? els.waWingetCustom.value : '';
    const wingetRes = parseWingetPackages(presetWinget, customWingetRaw);
    const scripts = els.waScriptsList
      ? Array.from(els.waScriptsList.querySelectorAll('input[type="checkbox"]:checked')).map((el) => el.value)
      : [];
    const builtinTasks = els.waBuiltinTasks
      ? Array.from(els.waBuiltinTasks.querySelectorAll('input[type="checkbox"]:checked')).map((el) => el.value)
      : [];
    const useConfigDrivers = Boolean(els.waOptConfigDrivers && els.waOptConfigDrivers.checked);
    const driverPack = (useConfigDrivers && els.waDriverPack) ? String(els.waDriverPack.value || '').trim() : '';
    return {
      online_drivers: Boolean(els.waOptOnlineDrivers && els.waOptOnlineDrivers.checked),
      use_config_drivers: useConfigDrivers,
      driver_pack: driverPack,
      winget_packages: wingetRes.packages,
      scripts,
      include_office365: Boolean(els.waOptOffice365 && els.waOptOffice365.checked),
      builtin_tasks: builtinTasks,
      lan_fix: Boolean(els.waOptLanFix && els.waOptLanFix.checked),
    };
  }

  function syncWinAgentSelectionSummary() {
    const summary = summarizeWinAgentCustomSelection(getWinAgentCustomSelection());
    if (els.waSelectionSummary) {
      els.waSelectionSummary.textContent = summary.label;
      els.waSelectionSummary.className = summary.total > 0 ? 'badge badge-ok' : 'badge badge-neutral';
    }
    return summary;
  }

  function clearWinAgentSelection() {
    [els.waWingetPresets, els.waScriptsList, els.waBuiltinTasks].forEach((container) => {
      if (!container) return;
      container.querySelectorAll('input[type="checkbox"]').forEach((cb) => { cb.checked = false; });
    });
    if (els.waWingetCustom) els.waWingetCustom.value = '';
    if (els.waOptOffice365) els.waOptOffice365.checked = false;
    if (els.waOptOnlineDrivers) els.waOptOnlineDrivers.checked = false;
    if (els.waOptConfigDrivers) els.waOptConfigDrivers.checked = false;
    if (els.waDriverPack) els.waDriverPack.value = '';
    if (els.waOptLanFix) els.waOptLanFix.checked = false;
    syncWinAgentSelectionSummary();
  }

  function switchWinAgentPickerTab(tabKey) {
    const key = String(tabKey || 'apps');
    state.activeWinAgentPickerTab = key;
    document.querySelectorAll('.wa-picker-tab[data-wa-tab]').forEach((btn) => {
      const active = btn.dataset.waTab === key;
      btn.classList.toggle('is-active', active);
      btn.setAttribute('aria-selected', active ? 'true' : 'false');
    });
    document.querySelectorAll('.wa-picker-pane[data-wa-pane]').forEach((pane) => {
      pane.classList.toggle('hidden', pane.dataset.waPane !== key);
    });
  }

  function renderWinAgentTaskCatalog(snap) {
    const catalog = (snap && snap.post_install) || { drivers: [], scripts: [], builtin_tasks: [], winget_presets: [] };
    const drivers = catalog.drivers || [];
    const scripts = catalog.scripts || [];
    const builtinTasks = catalog.builtin_tasks || [];
    const wingetPresets = catalog.winget_presets || [];
    const o365 = (snap && snap.office365_status) || null;

    if (els.waOffice365Note) {
      if (o365 && o365.ready) {
        els.waOffice365Note.textContent = `Bộ cài Office sẵn sàng (${formatBytes(o365.total_bytes || 0)}, ${o365.file_count || 0} tệp).`;
      } else {
        els.waOffice365Note.textContent = 'Chưa có bộ cài Office trong postinstall/office365/ (tải tại tab Cấu hình bung ảnh → Phần mềm).';
      }
    }

    const key = JSON.stringify({ drivers, scripts, builtinTasks, wingetPresets });
    if (key === state.lastWinAgentCatalogKey) return;
    state.lastWinAgentCatalogKey = key;

    // Preserve any checked values if catalog refreshes
    const prevSel = getWinAgentCustomSelection();
    const prevWg = new Set(prevSel.winget_packages.map((x) => x.toLowerCase()));
    const prevScr = new Set(prevSel.scripts);
    const prevTasks = new Set(prevSel.builtin_tasks);

    if (els.waWingetPresets) {
      const frag = document.createDocumentFragment();
      if (wingetPresets.length === 0) {
        const empty = document.createElement('span');
        empty.className = 'muted small';
        empty.textContent = 'Chưa có danh sách phần mềm gợi ý.';
        frag.appendChild(empty);
      } else {
        for (const p of wingetPresets) {
          const lbl = document.createElement('label');
          lbl.className = 'checkbox-row compact';
          if (p.description) lbl.title = p.description;
          const cb = document.createElement('input');
          cb.type = 'checkbox';
          cb.value = String(p.id || '');
          cb.checked = prevWg.has(cb.value.toLowerCase());
          cb.addEventListener('change', syncWinAgentSelectionSummary);
          const sp = document.createElement('span');
          sp.textContent = String(p.title || p.id || '');
          lbl.appendChild(cb);
          lbl.appendChild(sp);
          frag.appendChild(lbl);
        }
      }
      els.waWingetPresets.replaceChildren(frag);
    }

    if (els.waScriptsList) {
      const frag = document.createDocumentFragment();
      if (scripts.length === 0) {
        const empty = document.createElement('span');
        empty.className = 'muted small';
        empty.textContent = EMPTY_MESSAGES.scriptsText;
        frag.appendChild(empty);
      } else {
        for (const sc of scripts) {
          const name = String((sc && sc.name) || sc || '');
          if (!name) continue;
          const lbl = document.createElement('label');
          lbl.className = 'checkbox-row compact';
          const cb = document.createElement('input');
          cb.type = 'checkbox';
          cb.value = name;
          cb.checked = prevScr.has(name);
          cb.addEventListener('change', syncWinAgentSelectionSummary);
          const sp = document.createElement('span');
          sp.className = 'mono small';
          sp.textContent = name;
          lbl.appendChild(cb);
          lbl.appendChild(sp);
          frag.appendChild(lbl);
        }
      }
      els.waScriptsList.replaceChildren(frag);
    }

    if (els.waBuiltinTasks) {
      const frag = document.createDocumentFragment();
      const groups = groupBuiltinTasks(builtinTasks);
      if (groups.length === 0) {
        const empty = document.createElement('span');
        empty.className = 'muted small';
        empty.textContent = 'Chưa có tiện ích Windows nào.';
        frag.appendChild(empty);
      } else {
        for (const g of groups) {
          const box = document.createElement('div');
          box.className = 'pi-task-group';
          const head = document.createElement('div');
          head.className = 'pi-task-group-head';
          const title = document.createElement('span');
          title.className = 'pi-task-group-title';
          title.textContent = g.label;
          const actions = document.createElement('div');
          actions.className = 'pi-task-group-actions';
          const btnAll = document.createElement('button');
          btnAll.type = 'button';
          btnAll.className = 'btn btn-ghost btn-sm';
          btnAll.textContent = 'Chọn nhóm';
          btnAll.addEventListener('click', () => {
            box.querySelectorAll('input[type="checkbox"]').forEach((c) => { c.checked = true; });
            syncWinAgentSelectionSummary();
          });
          const btnNone = document.createElement('button');
          btnNone.type = 'button';
          btnNone.className = 'btn btn-ghost btn-sm';
          btnNone.textContent = 'Bỏ';
          btnNone.addEventListener('click', () => {
            box.querySelectorAll('input[type="checkbox"]').forEach((c) => { c.checked = false; });
            syncWinAgentSelectionSummary();
          });
          actions.appendChild(btnAll);
          actions.appendChild(btnNone);
          head.appendChild(title);
          head.appendChild(actions);
          box.appendChild(head);

          for (const t of g.tasks) {
            const lbl = document.createElement('label');
            lbl.className = 'checkbox-row compact';
            if (t.description) lbl.title = t.description;
            const cb = document.createElement('input');
            cb.type = 'checkbox';
            cb.value = String(t.id || '');
            cb.checked = prevTasks.has(cb.value);
            cb.addEventListener('change', syncWinAgentSelectionSummary);
            const sp = document.createElement('span');
            sp.textContent = String(t.title || t.id || '');
            lbl.appendChild(cb);
            lbl.appendChild(sp);
            box.appendChild(lbl);
          }
          frag.appendChild(box);
        }
      }
      els.waBuiltinTasks.replaceChildren(frag);
    }

    if (els.waDriverPack) {
      const prevPack = els.waDriverPack.value;
      const frag = document.createDocumentFragment();
      const optDef = document.createElement('option');
      optDef.value = '';
      optDef.textContent = '-- Tự khớp theo Model (từ Cấu hình) --';
      frag.appendChild(optDef);
      for (const d of drivers) {
        const name = String((d && d.name) || d || '');
        if (!name) continue;
        const opt = document.createElement('option');
        opt.value = name;
        opt.textContent = name;
        frag.appendChild(opt);
      }
      els.waDriverPack.replaceChildren(frag);
      els.waDriverPack.value = prevPack;
    }

    syncWinAgentSelectionSummary();
  }

  function syncWinAgentToolbarState() {
    const count = state.selectedWinAgentIds.size;
    if (els.winAgentsSelectedCount) {
      els.winAgentsSelectedCount.textContent = `Đã chọn: ${count} máy`;
    }
    const disabled = count === 0;
    if (els.btnWaDispatchRun) els.btnWaDispatchRun.disabled = disabled;
    if (els.btnWaDispatchUWFFreeze) els.btnWaDispatchUWFFreeze.disabled = disabled;
    if (els.btnWaDispatchUWFUnfreeze) els.btnWaDispatchUWFUnfreeze.disabled = disabled;
    if (els.btnWaDispatchReboot) els.btnWaDispatchReboot.disabled = disabled;
    if (els.btnWaDispatchShutdown) els.btnWaDispatchShutdown.disabled = disabled;
    if (els.btnWaDispatchUninstall) els.btnWaDispatchUninstall.disabled = disabled;
  }

  async function openWinAgentLogModal(agentId, label) {
    if (!els.logModal) return;
    els.logModal.classList.remove('hidden');
    if (els.logModalTitle) els.logModalTitle.textContent = `Log Windows Agent — ${label || agentId}`;
    if (els.logModalMeta) els.logModalMeta.textContent = 'Đang tải...';
    if (els.logModalNotice) els.logModalNotice.classList.add('hidden');
    if (els.logModalBody) els.logModalBody.textContent = '';
    try {
      const res = await fetch(`/api/win-agents/${encodeURIComponent(agentId)}/logs`);
      if (!res.ok) {
        throw new Error(`HTTP ${res.status}`);
      }
      const text = await res.text();
      if (els.logModalMeta) els.logModalMeta.textContent = `${formatBytes(text.length)}`;
      if (els.logModalBody) els.logModalBody.textContent = text || '(Chưa có log nào từ máy Windows này)';
    } catch (err) {
      if (els.logModalMeta) els.logModalMeta.textContent = 'Lỗi tải log';
      if (els.logModalBody) els.logModalBody.textContent = `Không thể tải log: ${err.message}`;
    }
  }

  async function dispatchWinAgentAction(action, overrideIds) {
    const selectedIds = Array.isArray(overrideIds) ? overrideIds : Array.from(state.selectedWinAgentIds);
    const custom = action === 'run_manifest' ? getWinAgentCustomSelection() : null;
    const { payload, error } = buildWinAgentDispatchPayload(selectedIds, action, null, custom);
    if (error) {
      if (els.winAgentsFeedback) {
        els.winAgentsFeedback.textContent = error;
        els.winAgentsFeedback.className = 'feedback-text error';
      }
      return;
    }

    if (action === 'reboot' && !window.confirm(`Khởi động lại ${payload.agent_ids.length} máy Windows đã chọn?`)) {
      return;
    }
    if (action === 'shutdown' && !window.confirm(`Tắt nguồn ${payload.agent_ids.length} máy Windows đã chọn?`)) {
      return;
    }
    if (action === 'uninstall' && !window.confirm(`Gỡ sạch LanDeployAgent (xóa Windows Service và thư mục cài đặt) trên ${payload.agent_ids.length} máy đã chọn?`)) {
      return;
    }
    if (action === 'uwf_freeze' && !window.confirm(`Bật đóng băng ổ C: (Windows UWF, Disk Overlay 4 GB) và khởi động lại ${payload.agent_ids.length} máy đã chọn? (Chỉ hỗ trợ Windows Enterprise / Education / LTSC)`)) {
      return;
    }
    if (action === 'uwf_unfreeze' && !window.confirm(`Mở băng Windows UWF và khởi động lại ${payload.agent_ids.length} máy đã chọn?`)) {
      return;
    }

    if (els.winAgentsFeedback) {
      els.winAgentsFeedback.textContent = 'Đang gửi lệnh...';
      els.winAgentsFeedback.className = 'feedback-text';
    }
    try {
      const resp = await apiRequest('/api/win-agents/dispatch', {
        method: 'POST',
        body: JSON.stringify(payload),
      });
      const queued = Number(resp && resp.dispatched) || payload.agent_ids.length;
      if (els.winAgentsFeedback) {
        els.winAgentsFeedback.textContent = `Đã đẩy lệnh (${action}) tới ${queued} máy Windows.`;
        els.winAgentsFeedback.className = 'feedback-text ok';
      }
      logEvent(`Đã đẩy lệnh ${action} tới ${queued} máy Windows.`, 'ok');
    } catch (err) {
      if (els.winAgentsFeedback) {
        els.winAgentsFeedback.textContent = `Lỗi đẩy lệnh: ${err.message}`;
        els.winAgentsFeedback.className = 'feedback-text error';
      }
    }
  }

  function renderWinAgents(snap) {
    renderWinAgentTaskCatalog(snap);
    const agents = Array.isArray(snap && snap.win_agents) ? snap.win_agents : [];
    const info = (snap && snap.win_agent) || {};
    const stats = summarizeWinAgents(agents);

    if (els.navWinAgentsCount) {
      els.navWinAgentsCount.textContent = String(stats.online);
      els.navWinAgentsCount.classList.toggle('hidden', stats.online === 0);
    }
    if (els.winAgentDiscoveryBadge) {
      const port = info.discovery_port || 18088;
      if (info.discovery_active) {
        els.winAgentDiscoveryBadge.textContent = `UDP Discovery :${port} — Hoạt động`;
        els.winAgentDiscoveryBadge.className = 'badge badge-ok';
      } else {
        els.winAgentDiscoveryBadge.textContent = `UDP Discovery :${port} — Tắt`;
        els.winAgentDiscoveryBadge.className = 'badge badge-neutral';
      }
    }
    if (els.btnDlWinAgentInstall && info.install_agent_cmd_url) {
      els.btnDlWinAgentInstall.href = info.install_agent_cmd_url;
    }
    if (els.btnDlWinAgentOneshot && info.oneshot_cmd_url) {
      els.btnDlWinAgentOneshot.href = info.oneshot_cmd_url;
    }
    if (els.btnDlWinAgentUninstall && info.uninstall_agent_cmd_url) {
      els.btnDlWinAgentUninstall.href = info.uninstall_agent_cmd_url;
    }

    const validIds = new Set(agents.map((a) => String(a.id || '')));
    for (const id of Array.from(state.selectedWinAgentIds)) {
      if (!validIds.has(id)) {
        state.selectedWinAgentIds.delete(id);
      }
    }

    if (!els.winAgentsTbody) return;
    if (agents.length === 0) {
      const tr = document.createElement('tr');
      tr.className = 'empty-row';
      const td = document.createElement('td');
      td.colSpan = 6;
      td.textContent = 'Chưa có máy Windows nào kết nối. Tải lan-deploy-install-agent.cmd ở trên và chạy bằng quyền Administrator trên máy phòng thực hành.';
      tr.appendChild(td);
      els.winAgentsTbody.replaceChildren(tr);
      if (els.waSelectAll) els.waSelectAll.checked = false;
      syncWinAgentToolbarState();
      return;
    }

    const frag = document.createDocumentFragment();
    for (const a of agents) {
      const vm = extractWinAgentViewModel(a);
      const tr = document.createElement('tr');
      const agentId = vm.id;
      const displayName = vm.displayName;

      // Col 1: Checkbox
      const tdCheck = document.createElement('td');
      tdCheck.className = 'col-check';
      const cb = document.createElement('input');
      cb.type = 'checkbox';
      cb.className = 'wa-row-check';
      cb.dataset.agentId = agentId;
      cb.checked = state.selectedWinAgentIds.has(agentId);
      cb.addEventListener('change', () => {
        if (cb.checked) {
          state.selectedWinAgentIds.add(agentId);
        } else {
          state.selectedWinAgentIds.delete(agentId);
        }
        if (els.waSelectAll) {
          els.waSelectAll.checked = agents.length > 0 && state.selectedWinAgentIds.size === agents.length;
        }
        syncWinAgentToolbarState();
      });
      tdCheck.appendChild(cb);
      tr.appendChild(tdCheck);

      // Col 2: DisplayName / Model / OS
      const tdName = document.createElement('td');
      const nameDiv = document.createElement('div');
      nameDiv.className = 'client-name';
      nameDiv.textContent = displayName;
      tdName.appendChild(nameDiv);
      const metaParts = [vm.model, vm.osVersion, vm.arch].filter(Boolean);
      if (metaParts.length > 0) {
        const subDiv = document.createElement('div');
        subDiv.className = 'muted small';
        subDiv.textContent = metaParts.join(' • ');
        tdName.appendChild(subDiv);
      }
      tr.appendChild(tdName);

      // Col 3: IP / MAC
      const tdNet = document.createElement('td');
      const ipDiv = document.createElement('div');
      ipDiv.className = 'mono';
      ipDiv.textContent = vm.ip || '--';
      tdNet.appendChild(ipDiv);
      if (vm.mac) {
        const macDiv = document.createElement('div');
        macDiv.className = 'muted small mono';
        macDiv.textContent = vm.mac;
        tdNet.appendChild(macDiv);
      }
      tr.appendChild(tdNet);

      // Col 4: Version
      const tdVer = document.createElement('td');
      tdVer.className = 'mono small';
      tdVer.textContent = vm.agentVersion || '--';
      tr.appendChild(tdVer);

      // Col 5: Status + progress + step/error
      const tdStatus = document.createElement('td');
      const stKey = vm.state;
      const badge = document.createElement('span');
      badge.className = stKey === 'online'
        ? 'badge badge-ok'
        : (stKey === 'busy' || stKey === 'uninstalling')
          ? 'badge badge-warn'
          : 'badge badge-neutral';
      badge.textContent = WINAGENT_STATE_LABELS[stKey] || stKey;
      tdStatus.appendChild(badge);
      if (vm.uwfState && WINAGENT_UWF_BADGES[vm.uwfState]) {
        const uwfMeta = WINAGENT_UWF_BADGES[vm.uwfState];
        const uwfWrap = document.createElement('div');
        uwfWrap.style.marginTop = '4px';
        const uwfBadge = document.createElement('span');
        uwfBadge.className = uwfMeta.cls;
        uwfBadge.textContent = uwfMeta.label;
        uwfWrap.appendChild(uwfBadge);
        tdStatus.appendChild(uwfWrap);
      }

      const pct = vm.progress;
      if (stKey === 'busy' || pct > 0) {
        const progWrap = document.createElement('div');
        progWrap.className = 'winagent-progress-wrap';
        const track = document.createElement('div');
        track.className = 'winagent-progress-track';
        const fill = document.createElement('div');
        fill.className = 'winagent-progress-fill';
        fill.style.width = `${pct}%`;
        track.appendChild(fill);
        const pctLabel = document.createElement('span');
        pctLabel.className = 'muted small tabular-nums';
        pctLabel.textContent = `${pct}%`;
        progWrap.appendChild(track);
        progWrap.appendChild(pctLabel);
        tdStatus.appendChild(progWrap);
      }
      if (vm.currentStep) {
        const stepDiv = document.createElement('div');
        stepDiv.className = 'muted small';
        stepDiv.textContent = vm.currentStep;
        tdStatus.appendChild(stepDiv);
      }
      if (vm.lastError) {
        const errDiv = document.createElement('div');
        errDiv.className = 'feedback-text error small';
        errDiv.textContent = vm.lastError;
        tdStatus.appendChild(errDiv);
      }
      tr.appendChild(tdStatus);

      // Col 6: Actions
      const tdAct = document.createElement('td');
      tdAct.className = 'col-actions';
      const actWrap = document.createElement('div');
      actWrap.className = 'winagent-row-actions';
      const btnLog = document.createElement('button');
      btnLog.type = 'button';
      btnLog.className = 'btn btn-outline btn-sm';
      btnLog.textContent = 'Xem log';
      btnLog.addEventListener('click', () => openWinAgentLogModal(agentId, displayName));
      actWrap.appendChild(btnLog);
      const btnUninstall = document.createElement('button');
      btnUninstall.type = 'button';
      btnUninstall.className = 'btn btn-danger btn-sm';
      btnUninstall.textContent = 'Gỡ Agent';
      btnUninstall.title = 'Gỡ sạch LanDeployAgent khỏi máy Windows này';
      btnUninstall.disabled = stKey === 'uninstalling';
      btnUninstall.addEventListener('click', () => dispatchWinAgentAction('uninstall', [agentId]));
      actWrap.appendChild(btnUninstall);
      tdAct.appendChild(actWrap);
      tr.appendChild(tdAct);

      frag.appendChild(tr);
    }

    els.winAgentsTbody.replaceChildren(frag);
    if (els.waSelectAll) {
      els.waSelectAll.checked = agents.length > 0 && state.selectedWinAgentIds.size === agents.length;
    }
    syncWinAgentToolbarState();
  }

  function renderServerUpdate(snap) {
    const info = (snap && snap.server_update) || null;
    const badge = formatServerUpdateBadge(info);
    if (els.updatePillDot) els.updatePillDot.className = `status-dot ${badge.dotClass}`;
    if (els.updatePillText) els.updatePillText.textContent = badge.label;

    if (!info) return;
    if (els.updCurVersion) els.updCurVersion.textContent = info.current_version || 'dev';
    if (els.updCurSha) els.updCurSha.textContent = info.current_sha256 ? info.current_sha256.slice(0, 12) : '--';
    if (els.updLatestName) els.updLatestName.textContent = info.release_name || info.latest_version || '--';
    if (els.updLatestSha) els.updLatestSha.textContent = info.latest_sha256 ? info.latest_sha256.slice(0, 12) : '--';
    if (els.updAssetInfo) {
      els.updAssetInfo.textContent = info.asset_name
        ? (info.asset_size_bytes ? `${info.asset_name} (${formatBytes(info.asset_size_bytes)})` : info.asset_name)
        : '--';
    }
    if (els.updReleaseLink && els.updReleaseNone) {
      if (info.release_url) {
        els.updReleaseLink.href = info.release_url;
        els.updReleaseLink.classList.remove('hidden');
        els.updReleaseNone.classList.add('hidden');
      } else {
        els.updReleaseLink.classList.add('hidden');
        els.updReleaseNone.classList.remove('hidden');
      }
    }
    if (els.updComponentsList) {
      const comps = Array.isArray(info.components) ? info.components : [];
      if (comps.length === 0) {
        els.updComponentsList.classList.add('hidden');
        els.updComponentsList.replaceChildren();
      } else {
        const frag = document.createDocumentFragment();
        for (const c of comps) {
          const row = document.createElement('div');
          row.className = 'upd-comp-row';
          const left = document.createElement('span');
          left.className = 'mono small';
          const sizeTxt = c.size_bytes ? ` (${formatBytes(c.size_bytes)})` : '';
          left.textContent = `${c.target_rel_path || c.name}${sizeTxt}`;
          const badgeEl = document.createElement('span');
          if (c.updated) {
            badgeEl.className = 'badge badge-ok';
            badgeEl.textContent = 'Đã cập nhật';
          } else if (c.update_available) {
            badgeEl.className = 'badge badge-warn';
            badgeEl.textContent = c.missing_locally ? 'Thiếu cục bộ' : 'Có bản mới';
          } else {
            badgeEl.className = 'badge badge-neutral';
            badgeEl.textContent = 'Mới nhất';
          }
          row.appendChild(left);
          row.appendChild(badgeEl);
          frag.appendChild(row);
        }
        els.updComponentsList.replaceChildren(frag);
        els.updComponentsList.classList.remove('hidden');
      }
    }
    if (els.updStatusBanner) {
      els.updStatusBanner.textContent = info.message || info.last_error || 'Nhấn "Kiểm tra cập nhật" để kiểm tra bản mới từ GitHub.';
      els.updStatusBanner.className = badge.tone ? `upd-status-banner ${badge.tone}` : 'upd-status-banner';
    }
    const busy = info.state === 'checking' || info.state === 'updating';
    if (els.btnUpdCheck) els.btnUpdCheck.disabled = busy;
    if (els.btnUpdApply) els.btnUpdApply.disabled = busy || !badge.canApply;
  }

  async function triggerServerUpdateCheck() {
    if (els.btnUpdCheck) els.btnUpdCheck.disabled = true;
    if (els.updStatusBanner) {
      els.updStatusBanner.textContent = 'Đang kiểm tra bản cập nhật từ GitHub Releases...';
      els.updStatusBanner.className = 'upd-status-banner warn';
    }
    try {
      const st = await apiRequest('/api/server/update/check', { method: 'POST' });
      if (state.snapshot) {
        state.snapshot = { ...state.snapshot, server_update: st };
        renderServerUpdate(state.snapshot);
      }
    } catch (err) {
      if (els.updStatusBanner) {
        els.updStatusBanner.textContent = `Lỗi kiểm tra cập nhật: ${err.message}`;
        els.updStatusBanner.className = 'upd-status-banner error';
      }
      if (els.btnUpdCheck) els.btnUpdCheck.disabled = false;
    }
  }

  async function triggerServerUpdateApply() {
    if (!window.confirm('Tải bản mới từ GitHub Releases, xác thực SHA256 và cập nhật file chạy LAN Deploy Server ngay bây giờ?')) {
      return;
    }
    if (els.btnUpdCheck) els.btnUpdCheck.disabled = true;
    if (els.btnUpdApply) els.btnUpdApply.disabled = true;
    if (els.updStatusBanner) {
      els.updStatusBanner.textContent = 'Đang tải và xác thực SHA256...';
      els.updStatusBanner.className = 'upd-status-banner warn';
    }
    try {
      const st = await apiRequest('/api/server/update/apply', { method: 'POST' });
      if (state.snapshot) {
        state.snapshot = { ...state.snapshot, server_update: st };
        renderServerUpdate(state.snapshot);
      }
      logEvent('Đã cập nhật file chạy server thành công (cần khởi động lại server).', 'ok');
    } catch (err) {
      if (els.updStatusBanner) {
        els.updStatusBanner.textContent = `Cập nhật thất bại: ${err.message}`;
        els.updStatusBanner.className = 'upd-status-banner error';
      }
      if (els.btnUpdCheck) els.btnUpdCheck.disabled = false;
    }
  }

  function applySnapshot(snap) {
    state.snapshot = snap;
    renderTopBar(snap);
    renderServerUpdate(snap);
    renderConfig(snap);
    renderNetworkHealth(snap);
    renderClients(snap);
    renderWinAgents(snap);
    renderNetworkDiagModal(snap);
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
    state.lastCustomPartsKey = '';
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
      custom_partitions: readCustomPartitionRows(els.cfgCustomPartsList),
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
      admin_pin: els.cfgAdminPIN ? els.cfgAdminPIN.value : '',
      multicast_enabled: Boolean(els.cfgMCEnabled && els.cfgMCEnabled.checked),
      multicast_min_clients: els.cfgMCMin ? els.cfgMCMin.value : 2,
      multicast_wait_sec: els.cfgMCWait ? els.cfgMCWait.value : 30,
      multicast_port_base: els.cfgMCPort ? els.cfgMCPort.value : 9000,
      multicast_max_bitrate: els.cfgMCBitrate ? els.cfgMCBitrate.value : '',
      network_auto_tune: els.cfgNetAutoTune ? Boolean(els.cfgNetAutoTune.checked) : true,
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
      pi_office365: getEditedOffice365Config(),
      pi_install_win_agent: Boolean(els.cfgPiInstallWinAgent && els.cfgPiInstallWinAgent.checked),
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
        const c = findClientById(clientId);
        const selDisk = resolveClientSelectedDisk(c);
        const allowRem = state.draftAllowRemovable[clientId] !== undefined
          ? Boolean(state.draftAllowRemovable[clientId])
          : Boolean(c && c.allow_removable_disk);
        const body = {
          target_disk: state.draftDisks[clientId] || (selDisk ? selDisk.path : ''),
          hostname: state.draftHosts[clientId] !== undefined
            ? state.draftHosts[clientId]
            : ((c && (c.assigned_hostname || c.default_hostname)) || ''),
          allow_removable_disk: allowRem,
        };
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/approve`, {
          method: 'POST',
          body: JSON.stringify(body),
        });
        delete state.draftDisks[clientId];
        delete state.draftHosts[clientId];
        delete state.draftAllowRemovable[clientId];
        logEvent(`Đã duyệt máy ${(c && c.display_name) || clientId} vào hàng đợi.`, 'ok');
      } else if (action === 'detail') {
        openClientDetailModal(clientId);
      } else if (action === 'layout') {
        openClientLayoutModal(clientId);
      } else if (action === 'reject') {
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/reject`, { method: 'POST' });
        logEvent(`Đã từ chối máy ${clientId}.`, 'warn');
      } else if (action === 'cancel') {
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/cancel`, { method: 'POST' });
        logEvent(`Đã hủy tác vụ bung ảnh máy ${clientId}.`, 'warn');
      } else if (action === 'multicast-kick') {
        const c = findClientById(clientId);
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/multicast-kick`, {
          method: 'POST',
          body: JSON.stringify({ reason: 'Kỹ thuật viên loại máy chậm khỏi đợt Multicast' }),
        });
        logEvent(`Đã loại máy ${(c && c.display_name) || clientId} khỏi đợt Multicast.`, 'warn');
      } else if (action === 'retry-unicast') {
        const c = findClientById(clientId);
        const selDisk = resolveClientSelectedDisk(c);
        const allowRem = state.draftAllowRemovable[clientId] !== undefined
          ? Boolean(state.draftAllowRemovable[clientId])
          : Boolean(c && c.allow_removable_disk);
        const body = {
          target_disk: state.draftDisks[clientId] || (selDisk ? selDisk.path : ''),
          hostname: state.draftHosts[clientId] !== undefined
            ? state.draftHosts[clientId]
            : ((c && (c.assigned_hostname || c.default_hostname)) || ''),
          allow_removable_disk: allowRem,
          force_unicast: true,
        };
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/approve`, {
          method: 'POST',
          body: JSON.stringify(body),
        });
        logEvent(`Đã duyệt bung lại máy ${(c && c.display_name) || clientId} qua Unicast.`, 'ok');
      } else if (action === 'net-probe') {
        const c = findClientById(clientId);
        await apiRequest(`/api/clients/${encodeURIComponent(clientId)}/probe`, { method: 'POST' });
        logEvent(`Đã xếp lịch đo tốc độ đường truyền cho ${(c && c.display_name) || clientId}.`, 'info');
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
    if (els.configActionBar) {
      els.configActionBar.classList.toggle('hidden', state.activeConfigTab === 'servernet');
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
    if (els.secNetworkHealth) els.secNetworkHealth.classList.toggle('hidden', !visible.clients);
    if (els.secClients) els.secClients.classList.toggle('hidden', !visible.clients);
    if (els.secWinAgents) els.secWinAgents.classList.toggle('hidden', !visible.winagents);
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
      if (els.cfgLayout && els.cfgLayout.value === 'custom') {
        updateGlobalCustomSummary();
      }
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


    if (els.cfgO365Product && els.cfgO365Channel) {
      els.cfgO365Product.addEventListener('change', () => {
        els.cfgO365Channel.value = defaultOfficeChannelForProduct(els.cfgO365Product.value);
      });
    }
    if (els.btnO365Download) {
      els.btnO365Download.addEventListener('click', async () => {
        const edited = getEditedOffice365Config();
        const { office365, error } = normalizeOffice365Config({ ...(edited || {}), enabled: true });
        if (error) {
          els.configFeedback.textContent = error;
          els.configFeedback.className = 'feedback-text error';
          return;
        }
        els.btnO365Download.disabled = true;
        els.configFeedback.textContent = 'Đang khởi chạy tải bộ cài Office (ODT) về máy chủ...';
        els.configFeedback.className = 'feedback-text';
        try {
          await apiRequest('/api/office365/download', {
            method: 'POST',
            body: JSON.stringify(office365),
          });
          els.configFeedback.textContent = 'Đã bắt đầu tải bộ cài Office về postinstall/office365/ — theo dõi tiến độ ngay trên khung này.';
          els.configFeedback.className = 'feedback-text success';
        } catch (err) {
          els.configFeedback.textContent = err.message || 'Không thể tải bộ cài Office.';
          els.configFeedback.className = 'feedback-text error';
        }
      });
    }
    if (els.btnO365SMBShare) {
      els.btnO365SMBShare.addEventListener('click', async () => {
        els.btnO365SMBShare.disabled = true;
        els.configFeedback.textContent = 'Đang bật chia sẻ SMB chỉ đọc cho thư mục postinstall/...';
        els.configFeedback.className = 'feedback-text';
        try {
          const res = await apiRequest('/api/smb/auto-share-postinstall', { method: 'POST' });
          els.configFeedback.textContent = `Đã chia sẻ SMB ${res.share_url} (user ${res.username} chỉ đọc).`;
          els.configFeedback.className = 'feedback-text success';
        } catch (err) {
          els.configFeedback.textContent = err.message || 'Không thể bật chia sẻ SMB postinstall/.';
          els.configFeedback.className = 'feedback-text error';
        } finally {
          els.btnO365SMBShare.disabled = false;
        }
      });
    }


    if (els.btnLANScanOpen) {
      els.btnLANScanOpen.addEventListener('click', openLANScanModal);
    }
    if (els.btnLANScanClose) {
      els.btnLANScanClose.addEventListener('click', closeLANScanModal);
    }
    if (els.btnLANScanRun) {
      els.btnLANScanRun.addEventListener('click', triggerLANScan);
    }
    if (els.lanScanFilter) {
      els.lanScanFilter.addEventListener('input', () => {
        if (state.snapshot) renderLANScanModal(state.snapshot);
      });
    }
    if (els.lanScanStatusFilter) {
      els.lanScanStatusFilter.addEventListener('change', () => {
        if (state.snapshot) renderLANScanModal(state.snapshot);
      });
    }
    if (els.lanScanModal) {
      els.lanScanModal.addEventListener('click', (ev) => {
        if (ev.target === els.lanScanModal) closeLANScanModal();
      });
    }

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

    if (els.btnMulticastKickTop) {
      els.btnMulticastKickTop.addEventListener('click', async () => {
        const targetId = els.btnMulticastKickTop.dataset.clientId;
        if (!targetId) return;
        await handleClientAction(targetId, 'multicast-kick');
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

    async function triggerMulticastProbe() {
      try {
        const report = await apiRequest('/api/multicast/probe', { method: 'POST' });
        logEvent(`Kiểm tra Multicast: ${report.summary || report.status || 'đã khởi chạy'}.`, report.status === 'unsupported' ? 'err' : 'info');
        await refreshSnapshot();
        openNetworkDiagModal();
      } catch (err) {
        logEvent(`Không thể kiểm tra Multicast: ${err.message}`, 'err');
      }
    }

    for (const btn of [els.btnNetMCProbe, els.btnCfgMCProbe, els.btnNetDiagMCProbe]) {
      if (btn) btn.addEventListener('click', triggerMulticastProbe);
    }
    if (els.btnNetDiagOpen) {
      els.btnNetDiagOpen.addEventListener('click', openNetworkDiagModal);
    }
    if (els.btnNetDiagClose) {
      els.btnNetDiagClose.addEventListener('click', closeNetworkDiagModal);
    }
    if (els.netDiagModal) {
      els.netDiagModal.addEventListener('click', (ev) => {
        if (ev.target === els.netDiagModal) closeNetworkDiagModal();
      });
    }
    if (els.btnNetDiagProbeAll) {
      els.btnNetDiagProbeAll.addEventListener('click', async () => {
        try {
          const res = await apiRequest('/api/network/probe', { method: 'POST' });
          logEvent(`Đã xếp hàng đo đường truyền lần lượt cho ${res.queued || 0} máy trạm.`, 'info');
        } catch (err) {
          logEvent(`Lỗi đo lại mạng tất cả máy: ${err.message}`, 'err');
        }
      });
    }

    if (els.btnAddCustomPart && els.cfgCustomPartsList) {
      els.btnAddCustomPart.addEventListener('click', () => {
        addCustomPartitionRow(els.cfgCustomPartsList, els.btnAddCustomPart);
        setConfigDirty(true);
        updateGlobalCustomSummary();
      });
    }

    if (els.cfgCustomPartsList) {
      els.cfgCustomPartsList.addEventListener('click', (ev) => {
        const rmBtn = ev.target.closest('.custom-part-remove');
        if (!rmBtn) return;
        removeCustomPartitionRow(els.cfgCustomPartsList, parseInt(rmBtn.dataset.partIdx, 10), els.btnAddCustomPart);
        setConfigDirty(true);
        updateGlobalCustomSummary();
      });
      els.cfgCustomPartsList.addEventListener('change', (ev) => {
        if (ev.target.classList.contains('custom-part-fill')) {
          const rows = readCustomPartitionRows(els.cfgCustomPartsList);
          renderCustomPartitionRows(els.cfgCustomPartsList, rows, els.btnAddCustomPart);
          setConfigDirty(true);
          updateGlobalCustomSummary();
        }
      });
    }

    els.btnApproveAll.addEventListener('click', async () => {
      try {
        const res = await apiRequest('/api/clients/approve-all', { method: 'POST' });
        const lvl = (res.skipped || 0) > 0 ? 'warn' : 'ok';
        logEvent(formatApproveAllSummary(res), lvl);
        if (res.skipped_reasons && typeof res.skipped_reasons === 'object') {
          for (const [cid, reason] of Object.entries(res.skipped_reasons)) {
            logEvent(`Bỏ qua ${cid}: ${reason}`, 'warn');
          }
        }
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
        // Reset USB confirmation whenever admin switches target disk
        delete state.draftAllowRemovable[clientId];
        if (state.snapshot) renderClients(state.snapshot);
      } else if (target.dataset.field === 'allow-removable') {
        state.draftAllowRemovable[clientId] = Boolean(target.checked);
        if (state.snapshot) renderClients(state.snapshot);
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

    if (els.btnDetailClose) els.btnDetailClose.addEventListener('click', closeClientDetailModal);
    if (els.detailModal) {
      els.detailModal.addEventListener('click', (ev) => {
        if (ev.target === els.detailModal) closeClientDetailModal();
      });
    }
    if (els.identityForm) {
      els.identityForm.addEventListener('submit', (ev) => {
        ev.preventDefault();
        saveClientIdentity(false);
      });
    }
    if (els.btnIdentityClear) {
      els.btnIdentityClear.addEventListener('click', () => saveClientIdentity(true));
    }

    if (els.btnLayoutClose) els.btnLayoutClose.addEventListener('click', closeClientLayoutModal);
    if (els.layoutModal) {
      els.layoutModal.addEventListener('click', (ev) => {
        if (ev.target === els.layoutModal) closeClientLayoutModal();
      });
    }
    if (els.clLayoutMode) els.clLayoutMode.addEventListener('change', syncClientLayoutModalUI);
    if (els.clCSize) els.clCSize.addEventListener('input', syncClientLayoutModalUI);
    if (els.btnClAddPart && els.clCustomList) {
      els.btnClAddPart.addEventListener('click', () => {
        addCustomPartitionRow(els.clCustomList, els.btnClAddPart);
        syncClientLayoutModalUI();
      });
    }
    if (els.clCustomList) {
      els.clCustomList.addEventListener('input', syncClientLayoutModalUI);
      els.clCustomList.addEventListener('click', (ev) => {
        const rmBtn = ev.target.closest('.custom-part-remove');
        if (!rmBtn) return;
        removeCustomPartitionRow(els.clCustomList, parseInt(rmBtn.dataset.partIdx, 10), els.btnClAddPart);
        syncClientLayoutModalUI();
      });
      els.clCustomList.addEventListener('change', (ev) => {
        if (ev.target.classList.contains('custom-part-fill')) {
          const rows = readCustomPartitionRows(els.clCustomList);
          renderCustomPartitionRows(els.clCustomList, rows, els.btnClAddPart);
          syncClientLayoutModalUI();
        }
      });
    }
    if (els.clientLayoutForm) {
      els.clientLayoutForm.addEventListener('submit', (ev) => {
        ev.preventDefault();
        saveClientLayoutOverride(false);
      });
    }
    if (els.btnClLayoutReset) {
      els.btnClLayoutReset.addEventListener('click', () => saveClientLayoutOverride(true));
    }

    if (els.waSelectAll) {
      els.waSelectAll.addEventListener('change', () => {
        const agents = Array.isArray(state.snapshot && state.snapshot.win_agents) ? state.snapshot.win_agents : [];
        if (els.waSelectAll.checked) {
          for (const a of agents) {
            if (a && a.id) state.selectedWinAgentIds.add(String(a.id));
          }
        } else {
          state.selectedWinAgentIds.clear();
        }
        if (state.snapshot) renderWinAgents(state.snapshot);
      });
    }
    if (els.btnWaDispatchRun) {
      els.btnWaDispatchRun.addEventListener('click', () => dispatchWinAgentAction('run_manifest'));
    }
    if (els.btnWaDispatchUWFFreeze) {
      els.btnWaDispatchUWFFreeze.addEventListener('click', () => dispatchWinAgentAction('uwf_freeze'));
    }
    if (els.btnWaDispatchUWFUnfreeze) {
      els.btnWaDispatchUWFUnfreeze.addEventListener('click', () => dispatchWinAgentAction('uwf_unfreeze'));
    }
    if (els.btnWaDispatchReboot) {
      els.btnWaDispatchReboot.addEventListener('click', () => dispatchWinAgentAction('reboot'));
    }
    if (els.btnWaDispatchShutdown) {
      els.btnWaDispatchShutdown.addEventListener('click', () => dispatchWinAgentAction('shutdown'));
    }
    if (els.btnWaDispatchUninstall) {
      els.btnWaDispatchUninstall.addEventListener('click', () => dispatchWinAgentAction('uninstall'));
    }
    document.querySelectorAll('.wa-picker-tab[data-wa-tab]').forEach((btn) => {
      btn.addEventListener('click', () => switchWinAgentPickerTab(btn.dataset.waTab));
    });
    if (els.btnWaClearSelection) {
      els.btnWaClearSelection.addEventListener('click', clearWinAgentSelection);
    }
    [els.waWingetCustom, els.waOptOffice365, els.waOptOnlineDrivers, els.waOptConfigDrivers, els.waDriverPack, els.waOptLanFix].forEach((el) => {
      if (!el) return;
      el.addEventListener('change', syncWinAgentSelectionSummary);
      if (el.tagName === 'INPUT' && el.type === 'text') {
        el.addEventListener('input', syncWinAgentSelectionSummary);
      }
    });
    if (els.btnServerUpdatePill && els.serverUpdateModal) {
      els.btnServerUpdatePill.addEventListener('click', () => {
        els.serverUpdateModal.classList.remove('hidden');
        if (state.snapshot) renderServerUpdate(state.snapshot);
      });
    }
    if (els.btnUpdClose && els.serverUpdateModal) {
      els.btnUpdClose.addEventListener('click', () => els.serverUpdateModal.classList.add('hidden'));
    }
    if (els.serverUpdateModal) {
      els.serverUpdateModal.addEventListener('click', (ev) => {
        if (ev.target === els.serverUpdateModal) {
          els.serverUpdateModal.classList.add('hidden');
        }
      });
    }
    if (els.btnUpdCheck) {
      els.btnUpdCheck.addEventListener('click', triggerServerUpdateCheck);
    }
    if (els.btnUpdApply) {
      els.btnUpdApply.addEventListener('click', triggerServerUpdateApply);
    }

    if (els.btnCopyWinAgentToken) {
      els.btnCopyWinAgentToken.addEventListener('click', async () => {
        const token = state.snapshot && state.snapshot.win_agent && state.snapshot.win_agent.cluster_token;
        if (!token) return;
        try {
          await navigator.clipboard.writeText(token);
          if (els.winAgentsFeedback) {
            els.winAgentsFeedback.textContent = 'Đã sao chép Cluster Token vào clipboard.';
            els.winAgentsFeedback.className = 'feedback-text ok';
          }
        } catch (_) {
          window.prompt('Cluster Token:', token);
        }
      });
    }

    document.addEventListener('keydown', (ev) => {
      if (ev.key === 'Escape') {
        if (els.netDiagModal && !els.netDiagModal.classList.contains('hidden')) {
          closeNetworkDiagModal();
          return;
        }
        if (els.detailModal && !els.detailModal.classList.contains('hidden')) {
          closeClientDetailModal();
          return;
        }
        if (els.layoutModal && !els.layoutModal.classList.contains('hidden')) {
          closeClientLayoutModal();
          return;
        }
        if (els.serverUpdateModal && !els.serverUpdateModal.classList.contains('hidden')) {
          els.serverUpdateModal.classList.add('hidden');
          return;
        }
        if (!els.logModal.classList.contains('hidden')) {
          logModalCtrl.close();
          return;
        }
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

    let authState = { authenticated: true, is_loopback: true };
    try {
      const res = await fetch('/api/auth/status', { cache: 'no-store' });
      if (res.ok) {
        authState = await res.json();
      }
    } catch (_) {
      // Fallback to normal snapshot probe if auth endpoint is unreachable.
    }

    const applyAuthView = (st) => {
      const authed = Boolean(st && st.authenticated);
      if (els.studioShell) els.studioShell.classList.toggle('hidden', !authed);
      if (els.clientPortal) els.clientPortal.classList.toggle('hidden', authed);
      if (els.btnAdminLogout) els.btnAdminLogout.classList.toggle('hidden', !authed || Boolean(st && st.is_loopback));
    };

    const startAdminSession = async () => {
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
    };

    if (els.adminLoginForm) {
      els.adminLoginForm.addEventListener('submit', async (e) => {
        e.preventDefault();
        const pin = els.adminPinInput ? els.adminPinInput.value.trim() : '';
        if (!pin) return;
        if (els.btnAdminLogin) els.btnAdminLogin.disabled = true;
        if (els.adminLoginError) {
          els.adminLoginError.textContent = '';
          els.adminLoginError.classList.add('hidden');
        }
        try {
          const res = await fetch('/api/auth/login', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ pin }),
          });
          const data = await res.json().catch(() => ({}));
          if (!res.ok) {
            throw new Error((data && data.error) || `HTTP ${res.status}`);
          }
          if (els.adminPinInput) els.adminPinInput.value = '';
          applyAuthView({ authenticated: true, is_loopback: Boolean(data.is_loopback) });
          await startAdminSession();
        } catch (err) {
          if (els.adminLoginError) {
            els.adminLoginError.textContent = err.message || 'Đăng nhập thất bại';
            els.adminLoginError.classList.remove('hidden');
          }
        } finally {
          if (els.btnAdminLogin) els.btnAdminLogin.disabled = false;
        }
      });
    }

    if (els.btnAdminLogout) {
      els.btnAdminLogout.addEventListener('click', async () => {
        try {
          await fetch('/api/auth/logout', { method: 'POST' });
        } catch (_) {}
        window.location.reload();
      });
    }

    applyAuthView(authState);
    if (!authState.authenticated) {
      return;
    }

    await startAdminSession();
  }

  bootstrap();

  let runtimeNetFormDirty = false;

  function openServerNetSubtab() {
    selectNavTab('config');
    selectConfigSubtab('servernet');
  }

  function syncRtNetPoolVisibility() {
    if (!els.rtNetPoolGroup || !els.rtNetMode) return;
    els.rtNetPoolGroup.classList.toggle('hidden', els.rtNetMode.value !== 'standalone');
  }

  function renderRuntimeNetwork(snapshot) {
    const rt = snapshot && snapshot.runtime_network;
    const badge = formatRuntimeNetworkBadge(rt, snapshot);
    if (els.rtBadgeDot) {
      els.rtBadgeDot.className = `status-dot ${badge.dotClass}`;
    }
    if (els.rtBadgeText) {
      els.rtBadgeText.textContent = badge.label;
    }
    if (els.cfgServernetBadge) {
      els.cfgServernetBadge.textContent = badge.stateText;
    }
    if (els.runtimePxeBanner) {
      const showBanner = Boolean(rt && (rt.pxe_state === 'standby' || rt.pxe_state === 'error'));
      els.runtimePxeBanner.classList.toggle('hidden', !showBanner);
      if (showBanner) {
        els.runtimePxeBanner.className = `alert ${rt.pxe_state === 'error' ? 'alert-danger' : 'alert-warn'} runtime-pxe-banner`;
        if (els.runtimePxeBannerTitle) {
          els.runtimePxeBannerTitle.textContent = rt.pxe_state === 'error'
            ? 'Không thể khởi chạy dịch vụ PXE'
            : 'PXE đang tạm dừng (Standby) để bảo vệ mạng LAN';
        }
        if (els.runtimePxeBannerMsg) {
          els.runtimePxeBannerMsg.textContent = rt.pxe_error || rt.standby_reason || '';
        }
      }
    }
    if (!rt) return;

    if (els.rtNetStateLabel) els.rtNetStateLabel.textContent = badge.stateText;
    if (els.rtNetActiveBind) {
      els.rtNetActiveBind.textContent = `${rt.interface || 'NIC'} (${rt.ip || '--'}) · ${rt.mode === 'standalone' ? 'Standalone' : 'ProxyDHCP'}`;
    }
    if (els.rtNetBootstrapInfo) {
      els.rtNetBootstrapInfo.textContent = `:${rt.http_port || 8080} · ${rt.root_dir || '.'}`;
    }
    if (els.rtNetCliNote) {
      els.rtNetCliNote.classList.toggle('hidden', !rt.cli_overridden);
    }
    if (els.rtNetAlert) {
      const msg = rt.busy_reason || rt.pxe_error || rt.standby_reason || '';
      els.rtNetAlert.classList.toggle('hidden', !msg);
      if (msg) {
        els.rtNetAlert.className = `alert ${(rt.pxe_error || rt.busy_reason) ? 'alert-danger' : 'alert-warn'} mt-8`;
        els.rtNetAlert.textContent = msg;
      }
    }
    if (els.btnRtNetApply) {
      els.btnRtNetApply.disabled = Boolean(rt.busy);
    }

    if (!runtimeNetFormDirty) {
      if (els.rtNetNic) {
        const list = Array.isArray(rt.interfaces) ? rt.interfaces.slice() : [];
        if (rt.ip && !list.some((n) => n.ip === rt.ip)) {
          list.unshift({ name: rt.interface || 'Hiện tại', ip: rt.ip, netmask: rt.mask || '255.255.255.0', mac: '' });
        }
        els.rtNetNic.replaceChildren();
        list.forEach((n) => {
          const opt = document.createElement('option');
          opt.value = `${n.name}|${n.ip}`;
          opt.dataset.iface = n.name || '';
          opt.dataset.ip = n.ip || '';
          opt.dataset.mask = n.netmask || '255.255.255.0';
          opt.textContent = `${n.name || 'NIC'} — ${n.ip}${n.mac ? ` (${n.mac})` : ''}`;
          if (n.ip === rt.ip && (!rt.interface || n.name === rt.interface)) {
            opt.selected = true;
          }
          els.rtNetNic.appendChild(opt);
        });
      }
      if (els.rtNetMode) els.rtNetMode.value = rt.mode === 'standalone' ? 'standalone' : 'proxy';
      if (els.rtNetPoolStart) els.rtNetPoolStart.value = rt.pool_start || '';
      if (els.rtNetPoolEnd) els.rtNetPoolEnd.value = rt.pool_end || '';
      if (els.rtNetMask) els.rtNetMask.value = rt.mask || '255.255.255.0';
      if (els.rtNetPxeEnabled) els.rtNetPxeEnabled.checked = Boolean(rt.pxe_enabled || rt.pxe_active);
      syncRtNetPoolVisibility();
    }
  }

  async function refreshRuntimeNetwork() {
    try {
      const res = await fetch('/api/runtime/network', { cache: 'no-store' });
      const data = await res.json();
      if (!res.ok) throw new Error((data && data.error) || `HTTP ${res.status}`);
      runtimeNetFormDirty = false;
      if (state.snapshot) {
        state.snapshot.runtime_network = data;
        renderRuntimeNetwork(state.snapshot);
      }
    } catch (err) {
      if (els.rtNetFeedback) els.rtNetFeedback.textContent = `Lỗi tải NIC: ${err.message}`;
    }
  }

  async function applyRuntimeNetwork() {
    if (!els.rtNetNic || !els.rtNetMode) return;
    const selectedOpt = els.rtNetNic.options[els.rtNetNic.selectedIndex];
    const iface = (selectedOpt && selectedOpt.dataset.iface) || '';
    const ip = (selectedOpt && selectedOpt.dataset.ip) || '';
    const payload = {
      mode: els.rtNetMode.value,
      interface: iface,
      ip,
      pool_start: els.rtNetPoolStart ? els.rtNetPoolStart.value.trim() : '',
      pool_end: els.rtNetPoolEnd ? els.rtNetPoolEnd.value.trim() : '',
      mask: els.rtNetMask ? els.rtNetMask.value.trim() : '255.255.255.0',
      pxe_enabled: els.rtNetPxeEnabled ? els.rtNetPxeEnabled.checked : true,
      persist: true,
    };
    if (els.btnRtNetApply) els.btnRtNetApply.disabled = true;
    if (els.rtNetFeedback) els.rtNetFeedback.textContent = 'Đang áp dụng & khởi động lại PXE...';
    try {
      const res = await fetch('/api/runtime/network', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error((data && data.error) || `HTTP ${res.status}`);
      }
      runtimeNetFormDirty = false;
      if (state.snapshot) {
        state.snapshot.runtime_network = data;
        state.snapshot.server_ip = data.ip;
        state.snapshot.interface_name = data.interface;
        state.snapshot.dhcp_mode = data.mode;
        state.snapshot.pxe_active = data.pxe_active;
        renderRuntimeNetwork(state.snapshot);
      }
      if (els.rtNetFeedback) {
        els.rtNetFeedback.textContent = data.pxe_error
          ? `Đã lưu nhưng PXE báo lỗi: ${data.pxe_error}`
          : 'Đã áp dụng & lưu vào config.json.';
      }
    } catch (err) {
      if (els.rtNetFeedback) els.rtNetFeedback.textContent = `Lỗi: ${err.message}`;
    } finally {
      if (els.btnRtNetApply) {
        els.btnRtNetApply.disabled = Boolean(state.snapshot && state.snapshot.runtime_network && state.snapshot.runtime_network.busy);
      }
    }
  }

  if (els.btnRuntimeNetBadge) els.btnRuntimeNetBadge.addEventListener('click', openServerNetSubtab);
  if (els.btnRuntimeBannerOpen) els.btnRuntimeBannerOpen.addEventListener('click', openServerNetSubtab);
  if (els.btnRtNetRefresh) els.btnRtNetRefresh.addEventListener('click', refreshRuntimeNetwork);
  if (els.btnRtNetApply) els.btnRtNetApply.addEventListener('click', applyRuntimeNetwork);
  if (els.rtNetMode) {
    els.rtNetMode.addEventListener('change', () => {
      runtimeNetFormDirty = true;
      syncRtNetPoolVisibility();
    });
  }
  if (els.rtNetNic) {
    els.rtNetNic.addEventListener('change', () => {
      runtimeNetFormDirty = true;
      const opt = els.rtNetNic.options[els.rtNetNic.selectedIndex];
      const ip = (opt && opt.dataset.ip) || '';
      const mask = (opt && opt.dataset.mask) || '255.255.255.0';
      const pool = suggestStandalonePoolForIP(ip);
      if (els.rtNetPoolStart && pool.start) els.rtNetPoolStart.value = pool.start;
      if (els.rtNetPoolEnd && pool.end) els.rtNetPoolEnd.value = pool.end;
      if (els.rtNetMask && mask) els.rtNetMask.value = mask;
    });
  }
  [els.rtNetPoolStart, els.rtNetPoolEnd, els.rtNetMask, els.rtNetPxeEnabled].forEach((node) => {
    if (node) node.addEventListener('change', () => { runtimeNetFormDirty = true; });
  });

})();
