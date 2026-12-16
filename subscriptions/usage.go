package subscriptions

import (
	"strconv"
	"strings"
)

// Keys of the Subscription-Userinfo header.
const (
	userinfoUpload   = "upload"
	userinfoDownload = "download"
	userinfoTotal    = "total"
	userinfoExpire   = "expire"
)

// field is the Usage value a header key sets; nil for keys this reads past.
func (u *Usage) field(key string) *int64 {
	switch key {
	case userinfoUpload:
		return &u.Upload
	case userinfoDownload:
		return &u.Download
	case userinfoTotal:
		return &u.Total
	case userinfoExpire:
		return &u.ExpiresAt
	}
	return nil
}

func parseUsage(header string) *Usage {
	if header == "" || len(header) > 1024 {
		return nil
	}
	usage := &Usage{}
	known := 0
	// Providers add keys, trailing semicolons, and empty values; one odd field
	// must not discard the volume the others report.
	for _, field := range strings.Split(header, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(field), "=")
		if !ok {
			continue
		}
		number, ok := parseWhole(strings.TrimSpace(value))
		if !ok {
			continue
		}
		if field := usage.field(strings.ToLower(strings.TrimSpace(key))); field != nil {
			*field = number
			known++
		}
	}
	if known == 0 {
		return nil
	}
	return usage
}

// parseWhole reads a non-negative byte count, also from a float such as 1e12.
func parseWhole(value string) (int64, bool) {
	if number, err := strconv.ParseInt(value, 10, 64); err == nil {
		return number, number >= 0
	}
	number, err := strconv.ParseFloat(value, 64)
	return int64(number), err == nil && number >= 0 && number < 1<<62
}
