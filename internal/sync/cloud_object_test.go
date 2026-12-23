package sync

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestPushS3SigV4(t *testing.T) {
	var gotMethod, gotPath, gotAuth, gotAmzDate, gotHash, gotBody string
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotMethod = r.Method
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotAmzDate = r.Header.Get("X-Amz-Date")
		gotHash = r.Header.Get("X-Amz-Content-Sha256")
		b, _ := io.ReadAll(r.Body)
		gotBody = string(b)
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	exp := NewExporter(Config{
		S3Bucket:         "acme-deliverables",
		S3Region:         "us-east-1",
		S3Prefix:         "chartes",
		S3Endpoint:       ts.URL,
		S3AccessKeyID:    "AKIAEXAMPLE123",
		S3SecretKey:      "supersecretkey",
		S3ForcePathStyle: true,
	})
	if !exp.Capabilities()["s3"] {
		t.Fatalf("expected s3 capability true")
	}

	res, err := exp.PushS3(context.Background(), "Finance", "q2-budget.xlsx", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet", []byte("xlsx-bytes"))
	if err != nil {
		t.Fatalf("PushS3: %v", err)
	}
	if gotMethod != http.MethodPut || gotPath != "/acme-deliverables/chartes/Finance/q2-budget.xlsx" {
		t.Fatalf("unexpected S3 request: %s %s", gotMethod, gotPath)
	}
	if !strings.HasPrefix(gotAuth, "AWS4-HMAC-SHA256 Credential=AKIAEXAMPLE123/") || !strings.Contains(gotAuth, "/us-east-1/s3/aws4_request, SignedHeaders=") || !strings.Contains(gotAuth, ", Signature=") {
		t.Fatalf("invalid SigV4 Authorization header: %s", gotAuth)
	}
	if gotAmzDate == "" || gotHash != sha256Hex([]byte("xlsx-bytes")) || gotBody != "xlsx-bytes" {
		t.Fatalf("SigV4 date/hash/body mismatch: date=%q hash=%q body=%q", gotAmzDate, gotHash, gotBody)
	}
	if res.RemoteID != "s3://acme-deliverables/chartes/Finance/q2-budget.xlsx" {
		t.Fatalf("unexpected RemoteID: %+v", res)
	}
}

func TestPushGCSServiceAccountJWT(t *testing.T) {
	// Reset package cache for deterministic test
	defaultGCSTokenCache.mu.Lock()
	defaultGCSTokenCache.token = ""
	defaultGCSTokenCache.mu.Unlock()

	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa.GenerateKey: %v", err)
	}
	pkcs8, err := x509.MarshalPKCS8PrivateKey(rsaKey)
	if err != nil {
		t.Fatalf("MarshalPKCS8PrivateKey: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: pkcs8})

	var gotAssertion, gotUploadBearer, gotUploadName, gotUploadBody string
	tokenSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		gotAssertion = r.FormValue("assertion")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"access_token":"ya29.test-gcs-token","expires_in":3600}`))
	}))
	defer tokenSrv.Close()

	gcsSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUploadBearer = r.Header.Get("Authorization")
		gotUploadName = r.URL.Query().Get("name")
		b, _ := io.ReadAll(r.Body)
		gotUploadBody = string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"id":"acme-gcs/chartes/Strategy/deck.pptx"}`))
	}))
	defer gcsSrv.Close()

	credsJSON, _ := json.Marshal(map[string]string{
		"client_email": "chartes@acme-gcp.iam.gserviceaccount.com",
		"private_key":  string(pemBytes),
		"token_uri":    tokenSrv.URL,
	})

	exp := NewExporter(Config{
		GCSBucket:          "acme-gcs",
		GCSPrefix:          "chartes",
		GCSCredentialsJSON: string(credsJSON),
		GCSUploadBaseURL:   gcsSrv.URL,
		GCSTokenURL:        tokenSrv.URL,
	})
	if !exp.Capabilities()["gcs"] {
		t.Fatalf("expected gcs capability true")
	}

	res, err := exp.PushGCS(context.Background(), "", "Strategy", "deck.pptx", "application/vnd.openxmlformats-officedocument.presentationml.presentation", []byte("pptx-bytes"))
	if err != nil {
		t.Fatalf("PushGCS: %v", err)
	}
	if strings.Count(gotAssertion, ".") != 2 {
		t.Fatalf("expected RS256 JWT assertion, got %q", gotAssertion)
	}
	if gotUploadBearer != "Bearer ya29.test-gcs-token" || gotUploadName != "chartes/Strategy/deck.pptx" || gotUploadBody != "pptx-bytes" {
		t.Fatalf("unexpected GCS upload: auth=%q name=%q body=%q", gotUploadBearer, gotUploadName, gotUploadBody)
	}
	if res.RemoteID != "gs://acme-gcs/chartes/Strategy/deck.pptx" {
		t.Fatalf("unexpected GCS RemoteID: %+v", res)
	}
}
