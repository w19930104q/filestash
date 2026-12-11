package quota

import (
	"fmt"
	"strconv"
	"strings"
)

// ParseSize parses a capacity expressed either as a plain byte count or with
// a binary/decimal unit. The accepted units are B, KB/K, MB/M, GB/G, TB/T,
// PB/P and their IEC equivalents (KiB, MiB, ...).
func ParseSize(value any) (int64, error) {
	switch v := value.(type) {
	case nil:
		return 0, nil
	case int:
		if v < 0 {
			return 0, fmt.Errorf("quota size cannot be negative: %d", v)
		}
		return int64(v), nil
	case int8:
		return ParseSize(int64(v))
	case int16:
		return ParseSize(int64(v))
	case int32:
		return ParseSize(int64(v))
	case int64:
		if v < 0 {
			return 0, fmt.Errorf("quota size cannot be negative: %d", v)
		}
		return v, nil
	case uint:
		return int64(v), nil
	case uint64:
		return int64(v), nil
	case float32:
		return ParseSize(float64(v))
	case float64:
		if v < 0 {
			return 0, fmt.Errorf("quota size cannot be negative: %v", v)
		}
		return int64(v), nil
	case string:
		return ParseSizeString(v)
	case []byte:
		return ParseSizeString(string(v))
	default:
		return 0, fmt.Errorf("unsupported quota size type %T", value)
	}
}

func ParseSizeString(raw string) (int64, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return 0, nil
	}

	// Plain integer values are bytes.
	if n, err := strconv.ParseInt(s, 10, 64); err == nil {
		if n < 0 {
			return 0, fmt.Errorf("quota size cannot be negative: %s", raw)
		}
		return n, nil
	}

	unitStart := len(s)
	for i, r := range s {
		if r >= '0' && r <= '9' || r == '.' || r == '-' || r == '+' {
			continue
		}
		unitStart = i
		break
	}
	numberPart := strings.TrimSpace(s[:unitStart])
	unit := strings.ToUpper(strings.TrimSpace(s[unitStart:]))
	number, err := strconv.ParseFloat(numberPart, 64)
	if err != nil {
		return 0, fmt.Errorf("invalid quota size %q: %w", raw, err)
	}
	if number < 0 {
		return 0, fmt.Errorf("quota size cannot be negative: %s", raw)
	}

	multiplier, ok := sizeUnitMultiplier(unit)
	if !ok {
		return 0, fmt.Errorf("unknown quota unit %q in %q", unit, raw)
	}
	return int64(number * float64(multiplier)), nil
}

func sizeUnitMultiplier(unit string) (int64, bool) {
	const (
		kb  int64 = 1000
		kib       = 1 << 10
		mb        = kb * 1000
		mib       = 1 << 20
		gb        = mb * 1000
		gib       = 1 << 30
		tb        = gb * 1000
		tib       = 1 << 40
		pb        = tb * 1000
		pib       = 1 << 50
	)
	switch unit {
	case "", "B", "BYTE", "BYTES":
		return 1, true
	case "K", "KB", "KILOBYTE", "KILOBYTES":
		return kb, true
	case "KI", "KIB", "KIBIBYTE", "KIBIBYTES":
		return kib, true
	case "M", "MB", "MEGABYTE", "MEGABYTES":
		return mb, true
	case "MI", "MIB", "MIBIBYTE", "MIBIBYTES":
		return mib, true
	case "G", "GB", "GIGABYTE", "GIGABYTES":
		return gb, true
	case "GI", "GIB", "GIBIBYTE", "GIBIBYTES":
		return gib, true
	case "T", "TB", "TERABYTE", "TERABYTES":
		return tb, true
	case "TI", "TIB", "TIBIBYTE", "TIBIBYTES":
		return tib, true
	case "P", "PB", "PETABYTE", "PETABYTES":
		return pb, true
	case "PI", "PIB", "PIBIBYTE", "PIBIBYTES":
		return pib, true
	default:
		return 0, false
	}
}

func FormatBytes(n int64) string {
	if n < 0 {
		n = 0
	}
	units := []string{"B", "KiB", "MiB", "GiB", "TiB", "PiB", "EiB"}
	value := float64(n)
	unit := 0
	for value >= 1024 && unit < len(units)-1 {
		value /= 1024
		unit++
	}
	if unit == 0 {
		return fmt.Sprintf("%d B", n)
	}
	return fmt.Sprintf("%.2f %s", value, units[unit])
}
