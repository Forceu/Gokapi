//go:build !noaws && !awsmock && proxyreject

package aws

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/forceu/gokapi/internal/models"
)

// A provider may sign header requests and still refuse presigned ones. Proxy
// downloads must not depend on a presigned URL then (#458).
func TestProxyDownloadSurvivesAProviderThatRejectsPresignedUrls(t *testing.T) {
	content := []byte("this is the file body, not an S3 error document")
	var sawPresigned bool

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("X-Amz-Signature") != "" {
			sawPresigned = true
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, "<Error><Code>AccessDenied</Code></Error>")
			return
		}
		if _, _, ok := r.BasicAuth(); ok {
			t.Errorf("the request carries basic auth instead of a signature")
		}
		w.Header().Set("Content-Type", "image/jpeg")
		_, _ = w.Write(content)
	}))
	defer server.Close()

	awsConfig = models.AwsConfig{
		Bucket:        "gokapi-test",
		Region:        "mock-region-1",
		KeyId:         "accId",
		KeySecret:     "accKey",
		Endpoint:      server.URL,
		ProxyDownload: true,
	}
	file := models.File{
		AwsBucket:   "gokapi-test",
		SHA1:        "testfile",
		Name:        "Testfile.jpg",
		ContentType: "image/jpeg",
	}

	recorder := httptest.NewRecorder()
	blocking, err := ServeFile(recorder, httptest.NewRequest(http.MethodGet, "/downloadFile", nil), file, true, false)
	if !blocking {
		t.Fatal("a proxy download must be reported as blocking")
	}
	if err != nil {
		t.Fatalf("proxy download failed: %v", err)
	}
	if sawPresigned {
		t.Error("the proxy downloaded through a presigned URL that the provider refuses")
	}
	if got := recorder.Body.Bytes(); string(got) != string(content) {
		t.Errorf("client got %q, want the file body %q", got, content)
	}
}
