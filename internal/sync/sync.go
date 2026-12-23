package sync

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// UploadResult is returned after syncing a compiled artifact (.xlsx/.docx/.pptx/.html)
// into a local mirror or cloud repository (OneDrive, SharePoint, Google Drive, Dropbox).
type UploadResult struct {
	Target   string `json:"target"`
	Filename string `json:"filename"`
	RemoteID string `json:"remote_id,omitempty"`
	WebURL   string `json:"web_url,omitempty"`
}

type Config struct {
	LocalMirrorDir string // Optional local/SMB/Syncthing folder for automatic file mirroring

	SharePointDriveID string
	SharePointFolder  string
	SharePointToken   string // Optional fallback; per-request OBO bearer token takes precedence
	OneDriveFolder    string
	OneDriveToken     string // Optional personal/business OneDrive bearer token (falls back to SharePointToken)
	GraphBaseURL      string // Default https://graph.microsoft.com/v1.0

	GDriveFolderID string
	GDriveToken    string // Optional fallback; per-request OAuth bearer token takes precedence
	GDriveBaseURL  string // Default https://www.googleapis.com

	DropboxFolder string
	DropboxToken  string

	// AWS S3 & S3-compatible object storage (Cloudflare R2, MinIO, DigitalOcean Spaces, Backblaze B2)
	S3Bucket         string
	S3Region         string
	S3Prefix         string
	S3Endpoint       string // Optional custom endpoint (e.g. https://<account>.r2.cloudflarestorage.com or http://minio:9000)
	S3AccessKeyID    string
	S3SecretKey      string
	S3SessionToken   string
	S3ForcePathStyle bool

	// Google Cloud Storage (GCS) — supports bearer token, Service Account JSON (RS256 JWT), or GCE/GKE/Cloud Run metadata server
	GCSBucket          string
	GCSPrefix          string
	GCSToken           string
	GCSCredentialsJSON string
	GCSUploadBaseURL   string // Default https://storage.googleapis.com
	GCSTokenURL        string // Override for tests; defaults to SA token_uri or metadata server
}

func ConfigFromEnv() Config {
	return Config{
		LocalMirrorDir:    strings.TrimSpace(os.Getenv("CHARTES_LOCAL_MIRROR_DIR")),
		SharePointDriveID: strings.TrimSpace(os.Getenv("CHARTES_SHAREPOINT_DRIVE_ID")),
		SharePointFolder:  strings.Trim(strings.TrimSpace(os.Getenv("CHARTES_SHAREPOINT_FOLDER")), "/"),
		SharePointToken:   strings.TrimSpace(os.Getenv("CHARTES_SHAREPOINT_TOKEN")),
		OneDriveFolder:    strings.Trim(strings.TrimSpace(os.Getenv("CHARTES_ONEDRIVE_FOLDER")), "/"),
		OneDriveToken:     strings.TrimSpace(os.Getenv("CHARTES_ONEDRIVE_TOKEN")),
		GraphBaseURL:      defaultStr(os.Getenv("CHARTES_GRAPH_BASE_URL"), "https://graph.microsoft.com/v1.0"),
		GDriveFolderID:    strings.TrimSpace(os.Getenv("CHARTES_GDRIVE_FOLDER_ID")),
		GDriveToken:       strings.TrimSpace(os.Getenv("CHARTES_GDRIVE_TOKEN")),
		GDriveBaseURL:     defaultStr(os.Getenv("CHARTES_GDRIVE_BASE_URL"), "https://www.googleapis.com"),
		DropboxFolder:     strings.Trim(strings.TrimSpace(os.Getenv("CHARTES_DROPBOX_FOLDER")), "/"),
		DropboxToken:      strings.TrimSpace(os.Getenv("CHARTES_DROPBOX_TOKEN")),

		S3Bucket:         strings.TrimSpace(os.Getenv("CHARTES_S3_BUCKET")),
		S3Region:         firstNonEmpty(os.Getenv("CHARTES_S3_REGION"), os.Getenv("AWS_REGION"), os.Getenv("AWS_DEFAULT_REGION"), "us-east-1"),
		S3Prefix:         strings.Trim(strings.TrimSpace(os.Getenv("CHARTES_S3_PREFIX")), "/"),
		S3Endpoint:       strings.TrimRight(strings.TrimSpace(os.Getenv("CHARTES_S3_ENDPOINT")), "/"),
		S3AccessKeyID:    firstNonEmpty(os.Getenv("CHARTES_S3_ACCESS_KEY_ID"), os.Getenv("AWS_ACCESS_KEY_ID")),
		S3SecretKey:      firstNonEmpty(os.Getenv("CHARTES_S3_SECRET_ACCESS_KEY"), os.Getenv("AWS_SECRET_ACCESS_KEY")),
		S3SessionToken:   firstNonEmpty(os.Getenv("CHARTES_S3_SESSION_TOKEN"), os.Getenv("AWS_SESSION_TOKEN")),
		S3ForcePathStyle: strings.EqualFold(strings.TrimSpace(os.Getenv("CHARTES_S3_FORCE_PATH_STYLE")), "true"),

		GCSBucket:          strings.TrimSpace(os.Getenv("CHARTES_GCS_BUCKET")),
		GCSPrefix:          strings.Trim(strings.TrimSpace(os.Getenv("CHARTES_GCS_PREFIX")), "/"),
		GCSToken:           strings.TrimSpace(os.Getenv("CHARTES_GCS_TOKEN")),
		GCSCredentialsJSON: loadGCSCredentialsEnv(),
		GCSUploadBaseURL:   defaultStr(os.Getenv("CHARTES_GCS_BASE_URL"), "https://storage.googleapis.com"),
	}
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if t := strings.TrimSpace(v); t != "" {
			return t
		}
	}
	return ""
}

func loadGCSCredentialsEnv() string {
	if raw := strings.TrimSpace(os.Getenv("CHARTES_GCS_CREDENTIALS_JSON")); raw != "" {
		return raw
	}
	for _, pathEnv := range []string{"CHARTES_GCS_CREDENTIALS_FILE", "GOOGLE_APPLICATION_CREDENTIALS"} {
		if p := strings.TrimSpace(os.Getenv(pathEnv)); p != "" {
			if b, err := os.ReadFile(p); err == nil {
				return strings.TrimSpace(string(b))
			}
		}
	}
	return ""
}

func defaultStr(v, d string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return d
	}
	return strings.TrimRight(v, "/")
}

type Exporter struct {
	cfg   Config
	oauth *StorageOAuth
	http  *http.Client
}

func NewExporter(cfg Config) *Exporter {
	if cfg.GraphBaseURL == "" {
		cfg.GraphBaseURL = "https://graph.microsoft.com/v1.0"
	}
	if cfg.GDriveBaseURL == "" {
		cfg.GDriveBaseURL = "https://www.googleapis.com"
	}
	return &Exporter{
		cfg:  cfg,
		http: &http.Client{Timeout: 60 * time.Second},
	}
}

func (e *Exporter) SetOAuth(so *StorageOAuth) { e.oauth = so }
func (e *Exporter) OAuth() *StorageOAuth      { return e.oauth }

func (e *Exporter) Capabilities() map[string]bool {
	return map[string]bool{
		"local":        true,
		"local_mirror": e.cfg.LocalMirrorDir != "",
		"onedrive":     e.cfg.OneDriveToken != "" || e.cfg.SharePointToken != "" || e.oauth.HasConnected("microsoft"),
		"sharepoint":   e.cfg.SharePointDriveID != "" && (e.cfg.SharePointToken != "" || e.oauth.HasConnected("microsoft")),
		"gdrive":       e.cfg.GDriveToken != "" || e.oauth.HasConnected("google"),
		"dropbox":      e.cfg.DropboxToken != "" || e.oauth.HasConnected("dropbox"),
		"s3":           e.cfg.S3Bucket != "" && e.cfg.S3AccessKeyID != "" && e.cfg.S3SecretKey != "",
		"gcs":          e.cfg.GCSBucket != "",
	}
}

// PushLocalMirror writes a compiled deliverable into a local or mounted shared folder
// (NAS / SMB / Syncthing / local OneDrive sync folder) with atomic rename.
func (e *Exporter) PushLocalMirror(folder, filename string, data []byte) (UploadResult, error) {
	base := strings.TrimSpace(e.cfg.LocalMirrorDir)
	if base == "" {
		return UploadResult{}, fmt.Errorf("local mirror directory is not configured (set CHARTES_LOCAL_MIRROR_DIR)")
	}
	cleanSub := filepath.Clean(strings.Trim(strings.TrimSpace(folder), "/\\"))
	if cleanSub == "." || strings.HasPrefix(cleanSub, "..") {
		cleanSub = ""
	}
	dir := base
	if cleanSub != "" {
		dir = filepath.Join(base, cleanSub)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return UploadResult{}, err
	}
	dst := filepath.Join(dir, filepath.Base(filename))
	tmp := dst + ".tmp"
	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return UploadResult{}, err
	}
	if err := os.Rename(tmp, dst); err != nil {
		_ = os.Remove(tmp)
		return UploadResult{}, err
	}
	return UploadResult{Target: "local_mirror", Filename: filepath.Base(filename), RemoteID: dst}, nil
}

// PushOneDrive uploads a file to the signed-in user's personal or business OneDrive
// via Microsoft Graph (/me/drive/root:/...).
func (e *Exporter) PushOneDrive(ctx context.Context, oboToken, folder, filename, contentType string, data []byte) (UploadResult, error) {
	tok := strings.TrimSpace(oboToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "microsoft")
	}
	if tok == "" {
		tok = e.cfg.OneDriveToken
	}
	if tok == "" {
		tok = e.cfg.SharePointToken
	}
	if folder == "" {
		folder = e.cfg.OneDriveFolder
	}
	if tok == "" {
		return UploadResult{}, fmt.Errorf("onedrive sync requires a Microsoft Graph bearer token (X-Upstream-Bearer) or CHARTES_ONEDRIVE_TOKEN")
	}
	folder = strings.Trim(folder, "/")
	path := url.PathEscape(filename)
	if folder != "" {
		segs := strings.Split(folder, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		path = strings.Join(segs, "/") + "/" + path
	}
	endpoint := fmt.Sprintf("%s/me/drive/root:/%s:/content", strings.TrimRight(e.cfg.GraphBaseURL, "/"), path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(data))
	if err != nil {
		return UploadResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", contentType)

	resp, err := e.http.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("onedrive upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var item struct {
		ID     string `json:"id"`
		WebURL string `json:"webUrl"`
	}
	_ = json.Unmarshal(body, &item)
	return UploadResult{
		Target:   "onedrive",
		Filename: filename,
		RemoteID: item.ID,
		WebURL:   item.WebURL,
	}, nil
}

// PushSharePoint uploads a file via Microsoft Graph API using either the caller's
// On-Behalf-Of (OBO) bearer token or the configured tenant token.
func (e *Exporter) PushSharePoint(ctx context.Context, oboToken, driveID, folder, filename, contentType string, data []byte) (UploadResult, error) {
	tok := strings.TrimSpace(oboToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "microsoft")
	}
	if tok == "" {
		tok = e.cfg.SharePointToken
	}
	if driveID == "" {
		driveID = e.cfg.SharePointDriveID
	}
	if folder == "" {
		folder = e.cfg.SharePointFolder
	}
	if tok == "" {
		return UploadResult{}, fmt.Errorf("sharepoint sync requires an OBO bearer token (X-Upstream-Bearer) or CHARTES_SHAREPOINT_TOKEN")
	}
	if driveID == "" {
		return UploadResult{}, fmt.Errorf("sharepoint drive_id is required (set drive_id or CHARTES_SHAREPOINT_DRIVE_ID)")
	}
	folder = strings.Trim(folder, "/")
	path := url.PathEscape(filename)
	if folder != "" {
		segs := strings.Split(folder, "/")
		for i, s := range segs {
			segs[i] = url.PathEscape(s)
		}
		path = strings.Join(segs, "/") + "/" + path
	}
	endpoint := fmt.Sprintf("%s/drives/%s/root:/%s:/content", strings.TrimRight(e.cfg.GraphBaseURL, "/"), url.PathEscape(driveID), path)
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(data))
	if err != nil {
		return UploadResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", contentType)

	resp, err := e.http.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("graph upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var item struct {
		ID     string `json:"id"`
		WebURL string `json:"webUrl"`
	}
	_ = json.Unmarshal(body, &item)
	return UploadResult{
		Target:   "sharepoint",
		Filename: filename,
		RemoteID: item.ID,
		WebURL:   item.WebURL,
	}, nil
}

// PushGDrive uploads a file via Google Drive v3 multipart upload. When convertNative is true
// and contentType is OOXML, Google Drive converts it to a native Google Doc/Sheet/Slide.
func (e *Exporter) PushGDrive(ctx context.Context, oauthToken, folderID, filename, contentType string, data []byte, convertNative bool) (UploadResult, error) {
	tok := strings.TrimSpace(oauthToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "google")
	}
	if tok == "" {
		tok = e.cfg.GDriveToken
	}
	if folderID == "" {
		folderID = e.cfg.GDriveFolderID
	}
	if tok == "" {
		return UploadResult{}, fmt.Errorf("gdrive sync requires an OAuth bearer token (X-Upstream-Bearer) or CHARTES_GDRIVE_TOKEN")
	}

	meta := map[string]any{"name": filename}
	if folderID != "" {
		meta["parents"] = []string{folderID}
	}
	if convertNative {
		switch contentType {
		case "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet":
			meta["mimeType"] = "application/vnd.google-apps.spreadsheet"
		case "application/vnd.openxmlformats-officedocument.wordprocessingml.document":
			meta["mimeType"] = "application/vnd.google-apps.document"
		case "application/vnd.openxmlformats-officedocument.presentationml.presentation":
			meta["mimeType"] = "application/vnd.google-apps.presentation"
		}
	}
	metaJSON, _ := json.Marshal(meta)

	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	mh := make(textproto.MIMEHeader)
	mh.Set("Content-Type", "application/json; charset=UTF-8")
	p1, err := mw.CreatePart(mh)
	if err != nil {
		return UploadResult{}, err
	}
	_, _ = p1.Write(metaJSON)

	fh := make(textproto.MIMEHeader)
	fh.Set("Content-Type", contentType)
	p2, err := mw.CreatePart(fh)
	if err != nil {
		return UploadResult{}, err
	}
	_, _ = p2.Write(data)
	_ = mw.Close()

	endpoint := fmt.Sprintf("%s/upload/drive/v3/files?uploadType=multipart&fields=id,webViewLink", strings.TrimRight(e.cfg.GDriveBaseURL, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, &bodyBuf)
	if err != nil {
		return UploadResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "multipart/related; boundary="+mw.Boundary())

	resp, err := e.http.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("gdrive upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(respBody)))
	}
	var item struct {
		ID          string `json:"id"`
		WebViewLink string `json:"webViewLink"`
	}
	_ = json.Unmarshal(respBody, &item)
	return UploadResult{
		Target:   "gdrive",
		Filename: filename,
		RemoteID: item.ID,
		WebURL:   item.WebViewLink,
	}, nil
}

// PushDropbox uploads a file to Dropbox using /2/files/upload (overwrite mode).
func (e *Exporter) PushDropbox(ctx context.Context, oauthToken, folder, filename string, data []byte) (UploadResult, error) {
	tok := strings.TrimSpace(oauthToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "dropbox")
	}
	if tok == "" {
		tok = e.cfg.DropboxToken
	}
	if tok == "" {
		return UploadResult{}, fmt.Errorf("dropbox sync requires a Dropbox OAuth connection or CHARTES_DROPBOX_TOKEN")
	}
	if folder == "" {
		folder = e.cfg.DropboxFolder
	}
	folder = strings.Trim(folder, "/")
	dbxPath := "/" + filename
	if folder != "" {
		dbxPath = "/" + folder + "/" + filename
	}
	argJSON, _ := json.Marshal(map[string]any{
		"path":       dbxPath,
		"mode":       "overwrite",
		"autorename": false,
		"mute":       false,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://content.dropboxapi.com/2/files/upload", bytes.NewReader(data))
	if err != nil {
		return UploadResult{}, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Dropbox-API-Arg", string(argJSON))
	resp, err := e.http.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("dropbox upload HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var item struct {
		ID          string `json:"id"`
		PathDisplay string `json:"path_display"`
	}
	_ = json.Unmarshal(body, &item)
	return UploadResult{Target: "dropbox", Filename: filename, RemoteID: item.ID, WebURL: "https://www.dropbox.com/home" + item.PathDisplay}, nil
}

// PullDropbox downloads a file from Dropbox (/2/files/download) for live source refreshes.
func (e *Exporter) PullDropbox(ctx context.Context, oauthToken, dbxPath string) ([]byte, error) {
	tok := strings.TrimSpace(oauthToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "dropbox")
	}
	if tok == "" {
		tok = e.cfg.DropboxToken
	}
	if tok == "" {
		return nil, fmt.Errorf("dropbox pull requires a Dropbox OAuth connection")
	}
	argJSON, _ := json.Marshal(map[string]string{"path": "/" + strings.TrimLeft(dbxPath, "/")})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://content.dropboxapi.com/2/files/download", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Dropbox-API-Arg", string(argJSON))
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, fmt.Errorf("dropbox download HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return io.ReadAll(io.LimitReader(resp.Body, 25<<20))
}

// PullOneDrive downloads a file by path from the signed-in user's OneDrive.
func (e *Exporter) PullOneDrive(ctx context.Context, oauthToken, remotePath string) ([]byte, error) {
	tok := strings.TrimSpace(oauthToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "microsoft")
	}
	if tok == "" {
		tok = e.cfg.OneDriveToken
	}
	if tok == "" {
		return nil, fmt.Errorf("onedrive pull requires Microsoft OAuth")
	}
	endpoint := fmt.Sprintf("%s/me/drive/root:/%s:/content", strings.TrimRight(e.cfg.GraphBaseURL, "/"), strings.TrimLeft(remotePath, "/"))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("onedrive pull HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 25<<20))
}

// PullGDrive downloads a file by file ID from Google Drive.
func (e *Exporter) PullGDrive(ctx context.Context, oauthToken, fileID string) ([]byte, error) {
	tok := strings.TrimSpace(oauthToken)
	if tok == "" {
		tok = e.oauth.ResolveToken(ctx, "google")
	}
	if tok == "" {
		tok = e.cfg.GDriveToken
	}
	if tok == "" {
		return nil, fmt.Errorf("gdrive pull requires Google OAuth")
	}
	endpoint := fmt.Sprintf("%s/drive/v3/files/%s?alt=media", strings.TrimRight(e.cfg.GDriveBaseURL, "/"), url.PathEscape(fileID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	resp, err := e.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("gdrive pull HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 25<<20))
}
