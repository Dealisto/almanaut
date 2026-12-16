package snmp

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/gosnmp/gosnmp"
)

// The v3 fixture starts with a known engine ID so the test exercises AuthPriv
// GET and GETBULK responses independently of engine discovery.
func scanUDPFixture(t *testing.T, version string, bulk func(*gosnmp.SnmpPacket)) (Observation, error) {
	t.Helper()
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	source := Source{ID: "fixture", Name: "Fixture", Target: "127.0.0.1", Port: uint16(server.LocalAddr().(*net.UDPAddr).Port), Version: version}
	if version == "3" {
		source.Username, source.AuthPassword, source.PrivacyPassword = "reader", "test-auth", "test-priv"
	} else {
		source.Community = "test-community"
	}
	endpoint := func(ctx context.Context) *gosnmp.GoSNMP {
		c := client(source, ctx)
		if c.Version == gosnmp.Version3 {
			c.SecurityParameters.(*gosnmp.UsmSecurityParameters).AuthoritativeEngineID = "fixture-engine"
		}
		return c
	}
	done := make(chan error, 1)
	go func() {
		buffer := make([]byte, 65535)
		decoder := endpoint(context.Background())
		if version == "3" {
			if err := decoder.SecurityParameters.InitSecurityKeys(); err != nil {
				done <- err
				return
			}
		}
		for {
			n, peer, err := server.ReadFrom(buffer)
			if err != nil {
				done <- nil
				return
			}
			packet, err := decoder.SnmpDecodePacket(buffer[:n])
			if err != nil {
				done <- err
				return
			}
			switch packet.PDUType {
			case gosnmp.GetRequest:
				for i, v := range packet.Variables {
					if v.Name == ".1.3.6.1.2.1.1.5.0" {
						packet.Variables[i].Type = gosnmp.OctetString
						packet.Variables[i].Value = []byte("fixture")
					} else {
						packet.Variables[i].Type = gosnmp.NoSuchInstance
					}
				}
			case gosnmp.GetBulkRequest:
				bulk(packet)
			default:
				done <- errors.New("collector issued a non-read PDU")
				return
			}
			packet.PDUType = gosnmp.GetResponse
			if packet.Version == gosnmp.Version3 {
				packet.MsgFlags = gosnmp.AuthPriv
				if err := decoder.SecurityParameters.InitPacket(packet); err != nil {
					done <- err
					return
				}
			}
			wire, err := packet.MarshalMsg()
			if err != nil {
				done <- err
				return
			}
			if _, err := server.WriteTo(wire, peer); err != nil {
				done <- err
				return
			}
		}
	}()
	collector := &Collector{open: func(ctx context.Context) transport { return endpoint(ctx) }}
	observed, err := collector.Scan(context.Background())
	server.Close()
	if serverErr := <-done; serverErr != nil {
		t.Fatalf("fixture: %v", serverErr)
	}
	return observed, err
}

func TestSNMPUDPUsesOnlyReadRequests(t *testing.T) {
	var requests int
	observed, err := scanUDPFixture(t, "2c", func(packet *gosnmp.SnmpPacket) {
		requests++
		packet.Variables[0].Type = gosnmp.EndOfMibView
	})
	if err != nil || observed.SystemName != "fixture" || requests < 10 {
		t.Fatalf("scan=%+v err=%v bulk requests=%d", observed, err, requests)
	}
}

func TestSNMPUDPWalkStatus(t *testing.T) {
	for _, version := range []string{"2c", "3"} {
		for _, tc := range []struct {
			name, column string
			status       gosnmp.SNMPError
		}{
			{"ifGenErr", ifBase + "2", gosnmp.GenErr},
			{"ifTooBig", ifBase + "2", gosnmp.TooBig},
			{"ifXGenErr", ifXBase + "1", gosnmp.GenErr},
			{"lldpLocalGenErr", localBase + "4", gosnmp.GenErr},
			{"lldpRemoteTooBig", remoteBase + "9", gosnmp.TooBig},
			{"normalEnds", ifBase + "2", gosnmp.NoSuchName},
		} {
			t.Run(version+"/"+tc.name, func(t *testing.T) {
				o, err := scanUDPFixture(t, version, func(packet *gosnmp.SnmpPacket) {
					v := &packet.Variables[0]
					switch v.Name {
					case tc.column:
						if tc.column == remoteBase+"9" {
							packet.Error, packet.Variables = tc.status, nil
							return
						}
						// Two bindings on the first page, then a status on the next.
						v.Name += ".9"
						v.Type, v.Value = gosnmp.OctetString, []byte("nine")
						packet.Variables = append(packet.Variables, gosnmp.SnmpPDU{Name: tc.column + ".10", Type: gosnmp.OctetString, Value: []byte("ten")})
					case tc.column + ".10":
						packet.Error = tc.status
						if tc.status == gosnmp.TooBig {
							packet.Variables = nil
						} else {
							packet.ErrorIndex = 1
						}
					case ifBase + "3":
						v.Name, v.Type, v.Value = ifBase+"3.9", gosnmp.Integer, 6
						packet.Variables = append(packet.Variables, gosnmp.SnmpPDU{Name: ifBase + "4.1", Type: gosnmp.Integer, Value: 0})
					case ifBase + "7":
						// An empty column can begin in the next subtree.
						v.Name, v.Type, v.Value = ifBase+"8.1", gosnmp.Integer, 1
					case ifBase + "5":
						v.Type = gosnmp.NoSuchObject
					case ifBase + "6":
						v.Type = gosnmp.NoSuchInstance
					default:
						v.Type = gosnmp.EndOfMibView
					}
				})
				switch {
				case tc.status == gosnmp.NoSuchName:
					if err != nil || !o.LLDPComplete || len(o.Interfaces) != 2 || o.Interfaces[0].Type != 6 || o.Interfaces[1].Name != "ten" {
						t.Fatalf("normal table boundaries: %+v, %v", o, err)
					}
				case tc.column == ifBase+"2" || tc.column == ifXBase+"1":
					if err == nil || len(o.Interfaces) != 0 {
						t.Fatalf("accepted partial IF-MIB: %+v, %v", o, err)
					}
				default:
					if err != nil || o.LLDPComplete || len(o.Neighbors) != 0 || len(o.Warnings) == 0 || len(o.Interfaces) != 1 {
						t.Fatalf("unexpected incomplete LLDP observation: %+v, %v", o, err)
					}
				}
			})
		}
	}
}
func TestSNMPUDPCancellationInterruptsBlockedRead(t *testing.T) {
	server, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer server.Close()
	collector, err := NewCollector(Source{ID: "fixture", Name: "Fixture", Target: "127.0.0.1", Port: uint16(server.LocalAddr().(*net.UDPAddr).Port), Version: "2c", Community: "test-community"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := collector.Scan(ctx); done <- err }()
	if err := server.SetReadDeadline(time.Now().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := server.ReadFrom(make([]byte, 65535)); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		if time.Since(started) > time.Second {
			t.Fatal("cancel did not interrupt request")
		}
	case <-time.After(time.Second):
		t.Fatal("cancelled request remained blocked")
	}
}
