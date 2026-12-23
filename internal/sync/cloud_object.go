package sync

import (
	"bytes"
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
)

type gcsTokenCache struct {
	mu      sync.Mutex
	token   string
	expires time.Time
}

var defaultGCSTokenCache gcsTokenCache

// PushS3 uploads a compiled artifact or sidecar to AWS S3 or any S3-compatible
// object store (Cloudflare R2, MinIO, DigitalOcean Spaces, Backblaze B2, Wasabi)
// using pure-Go AWS Signature Version 4 (zero external SDK dependencies).
func (e *Exporter) PushS3(ctx context.Context, folder, filename, contentType string, data []byte) (UploadResult, error) {
	bucket := strings.TrimSpace(e.cfg.S3Bucket)
	if bucket == "" {
		return UploadResult{}, fmt.Errorf("S3 sync requires CHARTES_S3_BUCKET")
	}
	ak := strings.TrimSpace(e.cfg.S3AccessKeyID)
	sk := strings.TrimSpace(e.cfg.S3SecretKey)
	if ak == "" || sk == "" {
		return UploadResult{}, fmt.Errorf("S3 sync requires CHARTES_S3_ACCESS_KEY_ID and CHARTES_S3_SECRET_ACCESS_KEY (or AWS_ACCESS_KEY_ID / AWS_SECRET_ACCESS_KEY)")
	}
	region := strings.TrimSpace(e.cfg.S3Region)
	if region == "" {
		region = "us-east-1"
	}

	key := buildObjectKey(e.cfg.S3Prefix, folder, filename)
	escapedKey := escapeS3Key(key)

	var targetURL string
	endpoint := strings.TrimRight(strings.TrimSpace(e.cfg.S3Endpoint), "/")
	if endpoint != "" {
		if e.cfg.S3ForcePathStyle || strings.Contains(endpoint, "127.0.0.1") || strings.Contains(endpoint, "localhost") {
			targetURL = fmt.Sprintf("%s/%s/%s", endpoint, url.PathEscape(bucket), escapedKey)
		} else {
			u, err := url.Parse(endpoint)
			if err != nil {
				return UploadResult{}, fmt.Errorf("invalid CHARTES_S3_ENDPOINT: %w", err)
			}
			u.Host = bucket + "." + u.Host
			u.Path = "/" + escapedKey
			targetURL = u.String()
		}
	} else if e.cfg.S3ForcePathStyle {
		targetURL = fmt.Sprintf("https://s3.%s.amazonaws.com/%s/%s", region, url.PathEscape(bucket), escapedKey)
	} else {
		targetURL = fmt.Sprintf("https://%s.s3.%s.amazonaws.com/%s", bucket, region, escapedKey)
	}

	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(data))
	if err != nil {
		return UploadResult{}, err
	}
	req.ContentLength = int64(len(data))
	req.Header.Set("Content-Type", contentType)

	now := time.Now().UTC()
	signAWSV4(req, ak, sk, strings.TrimSpace(e.cfg.S3SessionToken), region, "s3", data, now)

	resp, err := e.http.Do(req)
	if err != nil {
		return UploadResult{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return UploadResult{}, fmt.Errorf("s3 PUT %s failed (%d): %s", key, resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return UploadResult{
		Target:   "s3",
		Filename: path.Base(filename),
		RemoteID: fmt.Sprintf("s3://%s/%s", bucket, key),
		WebURL:   targetURL,
	}, nil
}

// PushGCS uploads a compiled artifact or sidecar to Google Cloud Storage via
// the JSON Media Upload API. Authentication resolves in priority order:
// 1. Per-request bearer token (oboToken)
// 2. CHARTES_GCS_TOKEN static bearer token
// 3. GCP Service Account JSON key (CHARTES_GCS_CREDENTIALS_JSON / GOOGLE_APPLICATION_CREDENTIALS) via pure-Go RS256 JWT
// 4. GCP Workload Identity / Cloud Run / GKE / GCE Metadata Server
func (e *Exporter) PushGCS(ctx context.Context, oboToken, folder, filename, contentType string, data []byte) (UploadResult, error) {
	bucket := strings.TrimSpace(e.cfg.GCSBucket)
	if bucket == "" {
		return UploadResult{}, fmt.Errorf("GCS sync requires CHARTES_GCS_BUCKET")
	}
	tok, err := e.resolveGCSToken(ctx, oboToken)
	if err != nil {
		return UploadResult{}, err
	}

	key := buildObjectKey(e.cfg.GCSPrefix, folder, filename)
	base := defaultStr(e.cfg.GCSUploadBaseURL, "https://storage.googleapis.com")
	u := fmt.Sprintf("%s/upload/storage/v1/b/%s/o?uploadType=media&name=%s",
		base, url.PathEscape(bucket), url.QueryEscape(key))

	if strings.TrimSpace(contentType) == "" {
		contentType = "application/octet-stream"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u, bytes.NewReader(data))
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
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if resp.StatusCode >= 300 {
		return UploadResult{}, fmt.Errorf("gcs upload %s failed (%d): %s", key, resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var obj struct {
		ID        string `json:"id"`
		MediaLink string `json:"mediaLink"`
	}
	_ = json.Unmarshal(body, &obj)
	webURL := fmt.Sprintf("https://storage.googleapis.com/%s/%s", bucket, escapeS3Key(key))
	return UploadResult{
		Target:   "gcs",
		Filename: path.Base(filename),
		RemoteID: fmt.Sprintf("gs://%s/%s", bucket, key),
		WebURL:   webURL,
	}, nil
}

func (e *Exporter) resolveGCSToken(ctx context.Context, oboToken string) (string, error) {
	if t := strings.TrimSpace(oboToken); t != "" {
		return t, nil
	}
	if t := strings.TrimSpace(e.cfg.GCSToken); t != "" {
		return t, nil
	}

	defaultGCSTokenCache.mu.Lock()
	if defaultGCSTokenCache.token != "" && time.Now().Before(defaultGCSTokenCache.expires) {
		t := defaultGCSTokenCache.token
		defaultGCSTokenCache.mu.Unlock()
		return t, nil
	}
	defaultGCSTokenCache.mu.Unlock()

	if creds := strings.TrimSpace(e.cfg.GCSCredentialsJSON); creds != "" {
		tok, ttl, err := e.exchangeGCPServiceAccountJWT(ctx, creds)
		if err != nil {
			return "", err
		}
		defaultGCSTokenCache.mu.Lock()
		defaultGCSTokenCache.token = tok
		defaultGCSTokenCache.expires = time.Now().Add(ttl)
		defaultGCSTokenCache.mu.Unlock()
		return tok, nil
	}

	// Fallback: GCE / GKE Workload Identity / Cloud Run metadata server
	metaURL := strings.TrimSpace(e.cfg.GCSTokenURL)
	if metaURL == "" {
		metaURL = "http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, metaURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Metadata-Flavor", "Google")
	cli := &http.Client{Timeout: 4 * time.Second}
	resp, err := cli.Do(req)
	if err != nil {
		return "", fmt.Errorf("GCS auth unavailable: set CHARTES_GCS_TOKEN, GOOGLE_APPLICATION_CREDENTIALS, or run on GCP Workload Identity (%w)", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("GCP metadata token HTTP %d", resp.StatusCode)
	}
	var out struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<10)).Decode(&out); err != nil || out.AccessToken == "" {
		return "", fmt.Errorf("invalid GCP metadata token response")
	}
	ttl := time.Duration(max(60, out.ExpiresIn-60)) * time.Second
	defaultGCSTokenCache.mu.Lock()
	defaultGCSTokenCache.token = out.AccessToken
	defaultGCSTokenCache.expires = time.Now().Add(ttl)
	defaultGCSTokenCache.mu.Unlock()
	return out.AccessToken, nil
}

func (e *Exporter) exchangeGCPServiceAccountJWT(ctx context.Context, credsJSON string) (string, time.Duration, error) {
	var sa struct {
		ClientEmail string `json:"client_email"`
		PrivateKey  string `json:"private_key"`
		TokenURI    string `json:"token_uri"`
	}
	if err := json.Unmarshal([]byte(credsJSON), &sa); err != nil {
		return "", 0, fmt.Errorf("parse GCS service account JSON: %w", err)
	}
	if sa.ClientEmail == "" || sa.PrivateKey == "" {
		return "", 0, fmt.Errorf("GCS service account JSON missing client_email or private_key")
	}
	tokenURI := strings.TrimSpace(e.cfg.GCSTokenURL)
	if tokenURI == "" {
		tokenURI = defaultStr(sa.TokenURI, "https://oauth2.googleapis.com/token")
	}

	block, _ := pem.Decode([]byte(sa.PrivateKey))
	if block == nil {
		return "", 0, fmt.Errorf("invalid PEM private_key in GCS service account JSON")
	}
	var rsaKey *rsa.PrivateKey
	if k, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		if rk, ok := k.(*rsa.PrivateKey); ok {
			rsaKey = rk
		}
	} else if rk, err2 := x509.ParsePKCS1PrivateKey(block.Bytes); err2 == nil {
		rsaKey = rk
	}
	if rsaKey == nil {
		return "", 0, fmt.Errorf("GCS service account private_key is not an RSA key")
	}

	now := time.Now().Unix()
	hdrJSON, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT"})
	clmJSON, _ := json.Marshal(map[string]any{
		"iss":   sa.ClientEmail,
		"scope": "https://www.googleapis.com/auth/devstorage.read_write",
		"aud":   tokenURI,
		"iat":   now,
		"exp":   now + 3600,
	})
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(clmJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, rsaKey, crypto.SHA256, sum[:])
	if err != nil {
		return "", 0, fmt.Errorf("sign GCS JWT: %w", err)
	}
	assertion := signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)

	form := url.Values{}
	form.Set("grant_type", "urn:ietf:params:oauth:grant-type:jwt-bearer")
	form.Set("assertion", assertion)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokenURI, strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := e.http.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 16<<10))
	if resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("GCS OAuth token exchange HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}
	var tokResp struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int    `json:"expires_in"`
	}
	if err := json.Unmarshal(body, &tokResp); err != nil || tokResp.AccessToken == "" {
		return "", 0, fmt.Errorf("GCS OAuth response missing access_token")
	}
	ttl := time.Duration(max(60, tokResp.ExpiresIn-60)) * time.Second
	return tokResp.AccessToken, ttl, nil
}

func buildObjectKey(prefix, folder, filename string) string {
	parts := make([]string, 0, 3)
	for _, seg := range []string{prefix, folder} {
		clean := strings.Trim(strings.ReplaceAll(strings.TrimSpace(seg), "\\", "/"), "/")
		if clean != "" && clean != "." && !strings.Contains(clean, "..") {
			parts = append(parts, clean)
		}
	}
	parts = append(parts, path.Base(strings.ReplaceAll(filename, "\\", "/")))
	return strings.Join(parts, "/")
}

func escapeS3Key(key string) string {
	segs := strings.Split(key, "/")
	for i, s := range segs {
		segs[i] = awsURIEscape(s)
	}
	return strings.Join(segs, "/")
}

func awsURIEscape(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '-' || c == '_' || c == '.' || c == '~' {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

func signAWSV4(req *http.Request, accessKey, secretKey, sessionToken, region, service string, payload []byte, now time.Time) {
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(payload)

	req.Header.Set("Host", req.URL.Host)
	req.Header.Set("X-Amz-Date", amzDate)
	req.Header.Set("X-Amz-Content-Sha256", payloadHash)
	if sessionToken != "" {
		req.Header.Set("X-Amz-Security-Token", sessionToken)
	}

	signedHeaderMap := map[string]string{
		"host":                 req.URL.Host,
		"x-amz-content-sha256": payloadHash,
		"x-amz-date":           amzDate,
	}
	if ct := strings.TrimSpace(req.Header.Get("Content-Type")); ct != "" {
		signedHeaderMap["content-type"] = ct
	}
	if sessionToken != "" {
		signedHeaderMap["x-amz-security-token"] = sessionToken
	}

	keys := make([]string, 0, len(signedHeaderMap))
	for k := range signedHeaderMap {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	var canonHeaders strings.Builder
	for _, k := range keys {
		canonHeaders.WriteString(k)
		canonHeaders.WriteByte(':')
		canonHeaders.WriteString(strings.TrimSpace(signedHeaderMap[k]))
		canonHeaders.WriteByte('\n')
	}
	signedHeaders := strings.Join(keys, ";")

	canonURI := req.URL.EscapedPath()
	if canonURI == "" {
		canonURI = "/"
	}
	canonRequest := strings.Join([]string{
		req.Method,
		canonURI,
		req.URL.RawQuery,
		canonHeaders.String(),
		signedHeaders,
		payloadHash,
	}, "\n")

	credentialScope := fmt.Sprintf("%s/%s/%s/aws4_request", dateStamp, region, service)
	stringToSign := strings.Join([]string{
		"AWS4-HMAC-SHA256",
		amzDate,
		credentialScope,
		sha256Hex([]byte(canonRequest)),
	}, "\n")

	kDate := hmacSHA256([]byte("AWS4"+secretKey), dateStamp)
	kRegion := hmacSHA256(kDate, region)
	kService := hmacSHA256(kRegion, service)
	kSigning := hmacSHA256(kService, "aws4_request")
	signature := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	authHeader := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		accessKey, credentialScope, signedHeaders, signature)
	req.Header.Set("Authorization", authHeader)
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	_, _ = m.Write([]byte(data))
	return m.Sum(nil)
}
