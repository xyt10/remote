package disco

import (
	"net/netip"
	"testing"

	"github.com/xyt10/remote/internal/key"
)

func TestRoundTrip(t *testing.T) {
	priv := key.NewPrivate()
	in := &Message{
		Type:      TypeCallMeMaybe,
		TxID:      NewTxID(),
		Endpoints: []netip.AddrPort{netip.MustParseAddrPort("1.2.3.4:5"), netip.MustParseAddrPort("[2001:db8::1]:41641")},
	}
	pkt := Encode(in, priv)
	out, err := Decode(pkt)
	if err != nil {
		t.Fatal(err)
	}
	if out.Sender != priv.Public() || out.TxID != in.TxID || len(out.Endpoints) != 2 || out.Endpoints[1] != in.Endpoints[1] {
		t.Fatalf("mismatch: %+v", out)
	}
	pkt[len(pkt)-70] ^= 1
	if _, err := Decode(pkt); err == nil {
		t.Fatal("tampered packet accepted")
	}
}

func TestPong(t *testing.T) {
	priv := key.NewPrivate()
	a := netip.MustParseAddrPort("10.0.0.7:1234")
	out, err := Decode(Encode(&Message{Type: TypePong, TxID: NewTxID(), Addr: a}, priv))
	if err != nil || out.Addr != a {
		t.Fatal(err, out)
	}
}
