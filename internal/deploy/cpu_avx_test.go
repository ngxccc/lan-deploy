package deploy

import "testing"

func TestParseCPUHasAVX(t *testing.T) {
	pentiumG2030 := `processor	: 0
vendor_id	: GenuineIntel
model name	: Intel(R) Pentium(R) CPU G2030 @ 3.00GHz
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr pge mca cmov pat pse36 clflush dts acpi mmx fxsr sse sse2 ss ht tm pbe syscall nx rdtscp lm constant_tsc arch_perfmon pebs bts rep_good nopl xtopology nonstop_tsc cpuid pni pclmulqdq dtes64 monitor ds_cpl vmx est tm2 ssse3 cx16 xtpr pdcm pcid sse4_1 sse4_2 popcnt tsc_deadline_timer xsave lahf_lm epb pti ssbd ibrs ibpb stibp tpr_shadow vnmi flexpriority ept vpid fsgsbase smep erms xsaveopt dtherm arat pln pts md_clear flush_l1d
`
	if got := parseCPUHasAVX(pentiumG2030); got == nil || *got {
		t.Fatalf("expected Pentium G2030 parseCPUHasAVX = false, got %v", got)
	}

	coreI5 := `processor	: 0
model name	: Intel(R) Core(TM) i5-10400 CPU @ 2.90GHz
flags		: fpu vme de pse tsc msr pae mce cx8 apic sep mtrr sse sse2 ssse3 sse4_1 sse4_2 avx avx2 bmi1 bmi2
`
	if got := parseCPUHasAVX(coreI5); got == nil || !*got {
		t.Fatalf("expected Core i5-10400 parseCPUHasAVX = true, got %v", got)
	}

	if got := parseCPUHasAVX("processor : 0\nmodel name : Unknown\n"); got != nil {
		t.Fatalf("expected nil when flags line is absent, got %v", *got)
	}
}
