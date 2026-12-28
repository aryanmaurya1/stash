package media

import (
	"path/filepath"
	"strings"
)

// Smart file section identifiers used in feed filter tabs.
const (
	SectionImage    = "image"
	SectionDocument = "document"
	SectionMedia    = "media"
	SectionArchive  = "archive"
)

// PreviewMIME maps previewable file extensions (and known config/dotfile names)
// to a UI kind and an explicit safe Content-Type so http.ServeContent never sniffs HTML.
func PreviewMIME(filename string) (kind, contentType string) {
	base := strings.ToLower(filepath.Base(filename))
	switch strings.TrimPrefix(base, ".") {
	case "dockerfile", "makefile", "caddyfile", "procfile", "vagrantfile", "gemfile", "rakefile",
		"kubeconfig", "config", "hosts", "license", "readme", "changelog",
		"env", "gitignore", "gitattributes", "dockerignore", "editorconfig", "bashrc", "zshrc", "profile":
		return "text", "text/plain; charset=utf-8"
	}
	if strings.HasPrefix(base, "dockerfile.") || strings.HasPrefix(base, ".env.") || strings.HasPrefix(base, "env.") {
		return "text", "text/plain; charset=utf-8"
	}

	switch strings.ToLower(filepath.Ext(filename)) {
	case ".png":
		return "image", "image/png"
	case ".jpg", ".jpeg":
		return "image", "image/jpeg"
	case ".gif":
		return "image", "image/gif"
	case ".webp":
		return "image", "image/webp"
	case ".avif":
		return "image", "image/avif"
	case ".bmp":
		return "image", "image/bmp"
	case ".ico":
		return "image", "image/x-icon"
	case ".mp4", ".m4v":
		return "video", "video/mp4"
	case ".webm":
		return "video", "video/webm"
	case ".mov":
		return "video", "video/quicktime"
	case ".ogv":
		return "video", "video/ogg"
	case ".mp3":
		return "audio", "audio/mpeg"
	case ".wav":
		return "audio", "audio/wav"
	case ".ogg", ".opus":
		return "audio", "audio/ogg"
	case ".m4a":
		return "audio", "audio/mp4"
	case ".flac":
		return "audio", "audio/flac"
	case ".aac":
		return "audio", "audio/aac"
	case ".pdf":
		return "pdf", "application/pdf"
	case ".txt", ".md", ".markdown", ".rst", ".json", ".jsonl", ".ndjson", ".log", ".csv", ".tsv",
		".yaml", ".yml", ".toml", ".ini", ".cfg", ".conf", ".properties", ".service", ".timer",
		".sh", ".bash", ".zsh", ".fish", ".ps1", ".bat", ".cmd",
		".xml", ".env", ".sql", ".graphql", ".proto",
		".go", ".mod", ".sum", ".py", ".js", ".mjs", ".cjs", ".ts", ".tsx", ".jsx",
		".rs", ".c", ".h", ".cpp", ".hpp", ".cc", ".java", ".kt", ".swift", ".cs", ".rb", ".php", ".lua", ".r", ".zig",
		".css", ".scss", ".less", ".vue", ".svelte",
		".tf", ".tfvars", ".hcl", ".nix", ".dockerfile", ".makefile", ".cmake",
		".pem", ".pub", ".crt", ".cer", ".csr", ".key", ".asc",
		".gitignore", ".gitattributes", ".dockerignore", ".editorconfig",
		".diff", ".patch":
		return "text", "text/plain; charset=utf-8"
	default:
		return "", ""
	}
}

// Kind returns the UI preview kind ("image", "video", "audio", "pdf", "text", or "") for filename.
func Kind(filename string) string {
	kind, _ := PreviewMIME(filename)
	return kind
}

// FileSection classifies filename into a smart feed section ("image", "document", "media", "archive", or "").
func FileSection(filename string) string {
	lower := strings.ToLower(filepath.Base(filename))
	for _, multi := range []string{".tar.gz", ".tar.bz2", ".tar.xz", ".tar.zst"} {
		if strings.HasSuffix(lower, multi) {
			return SectionArchive
		}
	}
	switch lower {
	case "readme", "license", "changelog", "config", "kubeconfig":
		return SectionDocument
	}
	switch strings.ToLower(filepath.Ext(lower)) {
	case ".png", ".jpg", ".jpeg", ".gif", ".webp", ".avif", ".bmp", ".ico", ".svg",
		".tif", ".tiff", ".heic", ".heif", ".jfif", ".psd", ".raw", ".dng":
		return SectionImage
	case ".pdf", ".doc", ".docx", ".odt", ".rtf", ".pages", ".tex",
		".xls", ".xlsx", ".ods", ".numbers", ".csv", ".tsv",
		".ppt", ".pptx", ".odp", ".keynote", ".epub", ".mobi", ".djvu",
		".txt", ".md", ".markdown", ".rst", ".org", ".log",
		".json", ".jsonl", ".ndjson", ".yaml", ".yml", ".toml", ".xml", ".ini", ".cfg", ".conf":
		return SectionDocument
	case ".mp4", ".m4v", ".webm", ".mov", ".ogv", ".mkv", ".avi", ".wmv", ".flv", ".3gp", ".mpeg", ".mpg",
		".mp3", ".wav", ".ogg", ".opus", ".m4a", ".flac", ".aac", ".wma", ".aiff":
		return SectionMedia
	case ".zip", ".tar", ".gz", ".tgz", ".bz2", ".tbz2", ".xz", ".txz", ".7z", ".rar", ".zst":
		return SectionArchive
	default:
		return ""
	}
}
