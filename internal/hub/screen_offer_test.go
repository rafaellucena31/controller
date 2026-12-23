package hub

import (
	"encoding/json"
	"slices"
	"testing"
	"time"
)

// O controller-server de uma máquina oferece o ecrã dela: os pedidos vão por
// ele, com o COMPILOT aberto ou fechado, só dentro da instância.
func TestScreenOffer(t *testing.T) {
	st, _ := OpenStore(t.TempDir())
	h := New(Config{PSK: testPSK, Store: st, Backend: &fakeBackend{}})
	const a, b = "instancia-a-0001", "instancia-b-0002"

	// Um COMPILOT que não deixa ver o ecrã: sem servidor, não se vê.
	var app, srv screenDesk
	desktop := dialMachine(t, h, a, Machine{ID: "maq-als-0001", Name: "ALS", Host: "PC-ALS.empresa.pt"}, true)
	app.serve(desktop)
	tablet := dialMachine(t, h, a, Machine{ID: "maq-tab-0001", Name: "Tablet", Kind: KindMobile}, false)
	other := dialMachine(t, h, b, Machine{ID: "maq-tab-0001", Name: "Tablet", Kind: KindMobile}, false)
	start := func(d *desk) string {
		if _, err := d.lc.Call(t.Context(), "screen.start", []byte(`{"machine":"maq-als-0001"}`), nil); err != nil {
			return err.Error()
		}
		return ""
	}
	listed := func() Machine {
		out, err := tablet.lc.Call(t.Context(), "machine.list", nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		var list []Machine
		json.Unmarshal(out, &list)
		i := slices.IndexFunc(list, func(m Machine) bool { return m.ID == "maq-als-0001" })
		if i < 0 {
			t.Fatalf("falta a máquina: %s", out)
		}
		return list[i]
	}
	if e := start(tablet); e != errScreenOff.Error() {
		t.Fatalf("sem servidor: %q", e)
	}
	if listed().ScreenServer {
		t.Fatal("diz que há servidor")
	}

	server := &desk{lc: dialHub(t, h, "")}
	srv.serve(server)
	if _, err := server.lc.Call(t.Context(), "screen.offer", []byte(`{"host":"pc-als"}`), nil); err == nil {
		t.Fatal("aceitou sem instância")
	}
	for _, c := range [][2]string{{"hub.hello", `{"instance":"` + a + `"}`}, {"screen.offer", `{"host":"pc-als"}`}, {"screen.offer", `{"host":"PC-ALS"}`}} {
		if _, err := server.lc.Call(t.Context(), c[0], []byte(c[1]), nil); err != nil {
			t.Fatalf("%s: %v", c[0], err)
		}
	}
	for _, bad := range []string{`{"host":"outra"}`, `{"host":" "}`} {
		if _, err := server.lc.Call(t.Context(), "screen.offer", []byte(bad), nil); err == nil {
			t.Fatalf("aceitou %s", bad)
		}
	}
	if !listed().ScreenServer {
		t.Fatal("não diz que há servidor")
	}
	if e := start(tablet); e != "" || len(srv.calls()) != 1 || len(app.calls()) != 0 {
		t.Fatalf("pelo servidor: %q %v %v", e, srv.calls(), app.calls())
	}
	if e := start(other); e != errScreenUnknown.Error() {
		t.Fatalf("de outra instância: %q", e)
	}

	// Com o COMPILOT fechado continua a ver-se.
	desktop.lc.Close()
	waitFor(t, func() bool { return !listed().Online })
	if m := listed(); !m.ScreenServer || start(tablet) != "" {
		t.Fatalf("com o COMPILOT fechado: %+v", m)
	}
	// O servidor também se foi: não há por onde.
	server.lc.Close()
	waitFor(t, func() bool { return !listed().ScreenServer })
	if e := start(tablet); e != errScreenOff.Error() {
		t.Fatalf("sem ninguém: %q", e)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("não aconteceu a tempo")
}
