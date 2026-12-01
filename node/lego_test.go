package node

import (
	"log"
	"os"
	"testing"

	"github.com/InazumaV/V2bX/conf"
)

var l *Lego

func init() {
	// Only initialize the ACME client when the real certificate tests are
	// explicitly enabled. NewLego fetches the ACME directory, so otherwise
	// every node test run would depend on network access.
	if os.Getenv("RUN_REAL_ACME_TEST") == "" {
		return
	}
	var err error
	l, err = NewLego(&conf.CertConfig{
		CertMode:   "dns",
		Email:      "test@test.com",
		CertDomain: "test.test.com",
		Provider:   "cloudflare",
		DNSEnv: map[string]string{
			"CF_DNS_API_TOKEN": "123",
		},
		CertFile: "./cert/1.pem",
		KeyFile:  "./cert/1.key",
	})
	if err != nil {
		log.Println(err)
		os.Exit(1)
	}
}

func TestLego_CreateCertByDns(t *testing.T) {
	if os.Getenv("RUN_REAL_ACME_TEST") == "" {
		t.Skip("skipping real ACME certificate test without real credentials")
	}
	err := l.CreateCert()
	if err != nil {
		t.Error(err)
	}
}

func TestLego_RenewCert(t *testing.T) {
	if os.Getenv("RUN_REAL_ACME_TEST") == "" {
		t.Skip("skipping real ACME certificate test without real credentials")
	}
	log.Println(l.RenewCert())
}
