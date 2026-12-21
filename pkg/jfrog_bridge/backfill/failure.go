package backfill

import "strings"

const failureStopCount = 20

func failureClass(err error) string {
	if err == nil {
		return ""
	}
	msg := strings.ToLower(err.Error())
	if strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded") {
		return "timeout"
	}
	if strings.Contains(msg, "401") || strings.Contains(msg, "403") {
		return "auth"
	}
	if strings.Contains(msg, "no such host") || strings.Contains(msg, "dial") {
		return "url"
	}
	if strings.Contains(msg, "bucket") {
		return "bucket"
	}
	return "other"
}

func stopClass(classes []string) (string, bool) {
	if len(classes) != failureStopCount {
		return "", false
	}
	class := classes[0]
	switch class {
	case "auth", "bucket", "url":
	default:
		return "", false
	}
	for _, item := range classes[1:] {
		if item != class {
			return "", false
		}
	}
	return class, true
}
