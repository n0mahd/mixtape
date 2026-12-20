package artifacts

import "strings"

// MIMEForPath returns the Content-Type for a file name or path. Text types include
// charset=utf-8; unknown extensions return application/octet-stream.
func MIMEForPath(path string) string {
	name := path
	if idx := strings.LastIndexByte(path, '/'); idx >= 0 {
		name = path[idx+1:]
	}
	ext := ""
	if idx := strings.LastIndexByte(name, '.'); idx >= 0 {
		ext = strings.ToLower(name[idx+1:])
	}
	switch ext {
	case "html", "htm":
		return "text/html; charset=utf-8"
	case "css":
		return "text/css; charset=utf-8"
	case "js", "mjs", "cjs":
		return "text/javascript; charset=utf-8"
	case "json", "map":
		return "application/json; charset=utf-8"
	case "webmanifest":
		return "application/manifest+json; charset=utf-8"
	case "md", "markdown":
		return "text/markdown; charset=utf-8"
	case "txt", "text", "log", "toml":
		return "text/plain; charset=utf-8"
	case "csv":
		return "text/csv; charset=utf-8"
	case "tsv":
		return "text/tab-separated-values; charset=utf-8"
	case "xml":
		return "application/xml; charset=utf-8"
	case "rss":
		return "application/rss+xml; charset=utf-8"
	case "atom":
		return "application/atom+xml; charset=utf-8"
	case "svg":
		return "image/svg+xml; charset=utf-8"
	case "yaml", "yml":
		return "text/yaml; charset=utf-8"
	case "ics":
		return "text/calendar; charset=utf-8"
	case "vtt":
		return "text/vtt; charset=utf-8"
	case "png":
		return "image/png"
	case "jpg", "jpeg":
		return "image/jpeg"
	case "gif":
		return "image/gif"
	case "webp":
		return "image/webp"
	case "avif":
		return "image/avif"
	case "ico":
		return "image/x-icon"
	case "bmp":
		return "image/bmp"
	case "woff":
		return "font/woff"
	case "woff2":
		return "font/woff2"
	case "ttf":
		return "font/ttf"
	case "otf":
		return "font/otf"
	case "mp3":
		return "audio/mpeg"
	case "wav":
		return "audio/wav"
	case "ogg", "oga":
		return "audio/ogg"
	case "m4a":
		return "audio/mp4"
	case "flac":
		return "audio/flac"
	case "mp4", "m4v":
		return "video/mp4"
	case "webm":
		return "video/webm"
	case "ogv":
		return "video/ogg"
	case "mov":
		return "video/quicktime"
	case "pdf":
		return "application/pdf"
	case "wasm":
		return "application/wasm"
	case "zip":
		return "application/zip"
	case "gz":
		return "application/gzip"
	case "glb":
		return "model/gltf-binary"
	case "gltf":
		return "model/gltf+json"
	default:
		return "application/octet-stream"
	}
}

// IsTextMIME reports whether mime is a text/* type or a UTF-8 structured text format
// that should be scanned for secrets or rendered.
func IsTextMIME(mime string) bool {
	return strings.HasPrefix(mime, "text/") || strings.Contains(mime, "charset=utf-8")
}
