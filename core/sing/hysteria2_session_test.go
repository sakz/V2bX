//go:build with_quic

package sing_test

import (
	"context"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/InazumaV/V2bX/api/panel"
	"github.com/InazumaV/V2bX/conf"
	vCore "github.com/InazumaV/V2bX/core"
	"github.com/InazumaV/V2bX/core/sing"
	sbtls "github.com/sagernet/sing-box/common/tls"
	log "github.com/sagernet/sing-box/log"
	"github.com/sagernet/sing-box/option"
	hy2client "github.com/sagernet/sing-quic/hysteria2"
	tuicclient "github.com/sagernet/sing-quic/tuic"
	"github.com/sagernet/sing/common/json/badoption"
	M "github.com/sagernet/sing/common/metadata"
	N "github.com/sagernet/sing/common/network"

	"github.com/gofrs/uuid/v5"
)

func freeUDPPort(t *testing.T) int {
	t.Helper()
	conn, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	port := conn.LocalAddr().(*net.UDPAddr).Port
	conn.Close()
	return port
}

func startEcho(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				io.Copy(c, c)
			}()
		}
	}()
	return l.Addr().String()
}

type packetClient interface {
	DialConn(ctx context.Context, destination M.Socksaddr) (net.Conn, error)
}

func roundTrip(t *testing.T, c packetClient, dest string) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := c.DialConn(ctx, M.ParseSocksaddr(dest))
	if err != nil {
		return err
	}
	defer conn.Close()
	if err = conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}
	payload := []byte("ping")
	if _, err = conn.Write(payload); err != nil {
		return err
	}
	buf := make([]byte, len(payload))
	if _, err = io.ReadFull(conn, buf); err != nil {
		return err
	}
	if string(buf) != string(payload) {
		return fmt.Errorf("echo mismatch: %q", buf)
	}
	return nil
}

func newHy2Client(t *testing.T, serverPort int, password string) *hy2client.Client {
	t.Helper()
	logger := log.NewNOPFactory().Logger()
	tlsConfig, err := sbtls.NewClient(context.Background(), logger, "test", option.OutboundTLSOptions{
		Enabled:    true,
		Insecure:   true,
		ServerName: "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	client, err := hy2client.NewClient(hy2client.ClientOptions{
		Context:       context.Background(),
		Dialer:        N.SystemDialer,
		Logger:        logger,
		ServerAddress: M.ParseSocksaddr(fmt.Sprintf("127.0.0.1:%d", serverPort)),
		Password:      password,
		TLSConfig:     tlsConfig,
		UDPDisabled:   true,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func newTUICClient(t *testing.T, serverPort int, userUUID string) *tuicclient.Client {
	t.Helper()
	logger := log.NewNOPFactory().Logger()
	tlsConfig, err := sbtls.NewClient(context.Background(), logger, "test", option.OutboundTLSOptions{
		Enabled:    true,
		Insecure:   true,
		ServerName: "test",
		ALPN:       badoption.Listable[string]{"h3"},
	})
	if err != nil {
		t.Fatal(err)
	}
	id, err := uuid.FromString(userUUID)
	if err != nil {
		t.Fatal(err)
	}
	client, err := tuicclient.NewClient(tuicclient.ClientOptions{
		Context:       context.Background(),
		Dialer:        N.SystemDialer,
		ServerAddress: M.ParseSocksaddr(fmt.Sprintf("127.0.0.1:%d", serverPort)),
		TLSConfig:     tlsConfig,
		UUID:          id,
		Password:      userUUID,
	})
	if err != nil {
		t.Fatal(err)
	}
	return client
}

// TestHysteria2UUIDChange reproduces the stale-session problem: after a
// hysteria2 user's uuid changes (delete old uuid + add new uuid with the same
// panel uid), a client that already authenticated must lose access.
func TestHysteria2UUIDChange(t *testing.T) {
	echoAddr := startEcho(t)
	port := freeUDPPort(t)
	tag := "hy2-in"

	nodeInfo := &panel.NodeInfo{
		Id:       1,
		Type:     "hysteria2",
		Security: panel.Tls,
		Common:   &panel.CommonNode{ServerPort: port},
		Hysteria2: &panel.Hysteria2Node{
			CommonNode: panel.CommonNode{ServerPort: port},
		},
	}
	core := startSingNode(t, tag, nodeInfo)

	addUsers := func(users ...panel.UserInfo) {
		t.Helper()
		if _, err := core.AddUsers(&vCore.AddUsersParams{Tag: tag, Users: users, NodeInfo: nodeInfo}); err != nil {
			t.Fatal(err)
		}
	}

	// user id 1 starts with uuid "uuid-a"
	addUsers(panel.UserInfo{Id: 1, Uuid: "uuid-a"})

	oldClient := newHy2Client(t, port, "uuid-a")
	if err := roundTrip(t, oldClient, echoAddr); err != nil {
		t.Fatalf("initial round trip with uuid-a failed: %v", err)
	}

	// panel changes the uuid of user id 1: delete old uuid, add new uuid.
	if err := core.DelUsers([]panel.UserInfo{{Id: 1, Uuid: "uuid-a"}}, tag, nodeInfo); err != nil {
		t.Fatal(err)
	}
	addUsers(panel.UserInfo{Id: 1, Uuid: "uuid-b"})

	// a brand-new client with the old uuid must be rejected.
	freshOldClient := newHy2Client(t, port, "uuid-a")
	if err := roundTrip(t, freshOldClient, echoAddr); err == nil {
		t.Error("new connection with deleted uuid-a unexpectedly succeeded")
	}

	// the old client still holds the authenticated QUIC session; it must be
	// rejected as well.
	if err := roundTrip(t, oldClient, echoAddr); err == nil {
		t.Error("existing session with deleted uuid-a still works")
	}

	// new uuid must work.
	newClient := newHy2Client(t, port, "uuid-b")
	if err := roundTrip(t, newClient, echoAddr); err != nil {
		t.Errorf("new connection with uuid-b failed: %v", err)
	}
}

// TestTUICUUIDChange is the tuic counterpart of TestHysteria2UUIDChange.
func TestTUICUUIDChange(t *testing.T) {
	echoAddr := startEcho(t)
	port := freeUDPPort(t)
	tag := "tuic-in"

	nodeInfo := &panel.NodeInfo{
		Id:       1,
		Type:     "tuic",
		Security: panel.Tls,
		Common:   &panel.CommonNode{ServerPort: port},
		Tuic:     &panel.TuicNode{CongestionControl: "cubic"},
	}
	core := startSingNode(t, tag, nodeInfo)

	addUsers := func(users ...panel.UserInfo) {
		t.Helper()
		if _, err := core.AddUsers(&vCore.AddUsersParams{Tag: tag, Users: users, NodeInfo: nodeInfo}); err != nil {
			t.Fatal(err)
		}
	}

	const (
		oldUUID = "11111111-1111-1111-1111-111111111111"
		newUUID = "22222222-2222-2222-2222-222222222222"
	)

	addUsers(panel.UserInfo{Id: 1, Uuid: oldUUID})

	oldClient := newTUICClient(t, port, oldUUID)
	if err := roundTrip(t, oldClient, echoAddr); err != nil {
		t.Fatalf("initial round trip with old uuid failed: %v", err)
	}

	if err := core.DelUsers([]panel.UserInfo{{Id: 1, Uuid: oldUUID}}, tag, nodeInfo); err != nil {
		t.Fatal(err)
	}
	addUsers(panel.UserInfo{Id: 1, Uuid: newUUID})

	freshOldClient := newTUICClient(t, port, oldUUID)
	if err := roundTrip(t, freshOldClient, echoAddr); err == nil {
		t.Error("new connection with deleted uuid unexpectedly succeeded")
	}

	if err := roundTrip(t, oldClient, echoAddr); err == nil {
		t.Error("existing session with deleted uuid still works")
	}

	newClient := newTUICClient(t, port, newUUID)
	if err := roundTrip(t, newClient, echoAddr); err != nil {
		t.Errorf("new connection with new uuid failed: %v", err)
	}
}

func startSingNode(t *testing.T, tag string, nodeInfo *panel.NodeInfo) vCore.Core {
	t.Helper()
	core, err := sing.New(&conf.CoreConfig{Type: "sing", SingConfig: conf.NewSingConfig()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { core.Close() })

	certPath, keyPath := writeTestCert(t)
	options := &conf.Options{
		Core:        "sing",
		ListenIP:    "127.0.0.1",
		SingOptions: conf.NewSingOptions(),
		CertConfig:  &conf.CertConfig{CertMode: "file", CertFile: certPath, KeyFile: keyPath},
	}
	if err = core.AddNode(tag, nodeInfo, options); err != nil {
		t.Fatal(err)
	}
	if err = core.Start(); err != nil {
		t.Fatal(err)
	}
	return core
}

func writeTestCert(t *testing.T) (certPath string, keyPath string) {
	t.Helper()
	privateKeyPem, publicKeyPem, err := sbtls.GenerateCertificate(nil, nil, time.Now, "test", time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "cert.pem")
	keyPath = filepath.Join(dir, "key.pem")
	if err = os.WriteFile(certPath, publicKeyPem, 0o600); err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(keyPath, privateKeyPem, 0o600); err != nil {
		t.Fatal(err)
	}
	return certPath, keyPath
}
