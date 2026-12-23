//go:build linux && (amd64 || arm64)

package destination

import (
	"context"
	"errors"
	"os"
	"path"
	"strings"
	"testing"
)

const (
	nvmeTestPCI        = "devices/pci0000:00/0000:00:01.0/0000:01:00.0"
	nvmeTestController = nvmeTestPCI + "/nvme/nvme0"
	nvmeTestNamespace  = nvmeTestController + "/nvme0n1"
	nvmeTestPartition  = nvmeTestNamespace + "/nvme0n1p2"
)

type nvmeFake struct {
	links map[string]string
	texts map[string]string
	empty map[string]error
	fail  map[string]error
	calls int
	after func(int)
}

func (f *nvmeFake) call(op, p string) error {
	f.calls++
	if f.after != nil {
		f.after(f.calls)
	}
	return f.fail[op+":"+p]
}

func (f *nvmeFake) ResolveDir(p string) (string, error) {
	if err := f.call("resolve", p); err != nil {
		return "", err
	}
	if s, ok := f.links[p]; ok {
		return s, nil
	}
	return "", os.ErrNotExist
}

func (f *nvmeFake) ReadText(p string) (string, error) {
	if err := f.call("read", p); err != nil {
		return "", err
	}
	if s, ok := f.texts[p]; ok {
		return s, nil
	}
	return "", os.ErrNotExist
}

func (f *nvmeFake) EmptyDir(p string) error {
	if err := f.call("empty", p); err != nil {
		return err
	}
	if err, ok := f.empty[p]; ok {
		return err
	}
	return os.ErrNotExist
}

func nvmeFixture(partition bool) (*nvmeFake, string, nvmeProof) {
	f := &nvmeFake{
		links: map[string]string{
			"dev/block/259:0":                 nvmeTestNamespace,
			nvmeTestNamespace + "/subsystem":  "class/block",
			nvmeTestNamespace + "/device":     nvmeTestController,
			nvmeTestController + "/subsystem": "class/nvme",
			nvmeTestController + "/device":    nvmeTestPCI,
			nvmeTestPCI + "/subsystem":        "bus/pci",
			nvmeTestPCI + "/driver":           "bus/pci/drivers/nvme",
		},
		texts: map[string]string{
			nvmeTestNamespace + "/dev":        "259:0\n",
			nvmeTestNamespace + "/nsid":       "1\n",
			nvmeTestController + "/transport": "pcie\n",
			nvmeTestController + "/state":     "live\n",
			nvmeTestController + "/address":   "0000:01:00.0\n",
			nvmeTestPCI + "/class":            "0x010802\n",
		},
		empty: map[string]error{nvmeTestNamespace + "/slaves": nil},
		fail:  make(map[string]error),
	}
	want := nvmeProof{DataDevice: "259:0", NamespaceDevice: "259:0", NamespacePath: nvmeTestNamespace,
		ControllerPath: nvmeTestController, PCIPath: nvmeTestPCI, NamespaceID: "1"}
	if partition {
		delete(f.links, "dev/block/259:0")
		f.links["dev/block/259:2"] = nvmeTestPartition
		f.links[nvmeTestPartition+"/subsystem"] = "class/block"
		f.texts[nvmeTestPartition+"/dev"] = "259:2\n"
		f.texts[nvmeTestPartition+"/partition"] = "2\n"
		want.DataDevice, want.Partition, want.PartitionNumber = "259:2", true, "2"
	}
	return f, want.DataDevice, want
}

func TestNVMePartitionDeviceDrift(t *testing.T) {
	f, device, want := nvmeFixture(true)
	f.texts[nvmeTestNamespace+"/dev"] = "259:7\n"
	got, err := proveNVMe(context.Background(), device, f)
	if err != nil || got == want || got.NamespaceDevice != "259:7" {
		t.Fatalf("parent device drift lost: %+v, %v", got, err)
	}
}

func TestNVMeSinglePCIComponent(t *testing.T) {
	f, device, want := nvmeFixture(false)
	oldPCI := nvmeTestPCI
	newPCI := "devices/pci0000:00/0000:00:01.0"
	links := make(map[string]string)
	for p, value := range f.links {
		links[strings.ReplaceAll(p, oldPCI, newPCI)] = strings.ReplaceAll(value, oldPCI, newPCI)
	}
	f.links = links
	texts := make(map[string]string)
	for p, value := range f.texts {
		texts[strings.ReplaceAll(p, oldPCI, newPCI)] = strings.TrimSuffix(value, "\n")
	}
	f.texts = texts
	controller := newPCI + "/nvme/nvme0"
	namespace := controller + "/nvme0n1"
	f.texts[controller+"/address"] = "0000:00:01.0"
	f.empty = map[string]error{namespace + "/slaves": nil}
	want.NamespacePath, want.ControllerPath, want.PCIPath = namespace, controller, newPCI
	got, err := proveNVMe(context.Background(), device, f)
	if err != nil || got != want {
		t.Fatalf("single PCI component: %+v, %v; want %+v", got, err, want)
	}
}

func TestNVMeProof(t *testing.T) {
	for _, partition := range []bool{false, true} {
		f, device, want := nvmeFixture(partition)
		got, err := proveNVMe(context.Background(), device, f)
		if err != nil || got != want || f.calls > 20 {
			t.Fatalf("partition %t: got %+v, %v, calls %d; want %+v", partition, got, err, f.calls, want)
		}
		f.calls = 0
		again, err := proveNVMe(context.Background(), device, f)
		if err != nil || again != got {
			t.Fatalf("unstable proof: %+v, %v", again, err)
		}
		// A namespace's name is not its nsid. Both valid values must be
		// retained so that a later proof detects this critical drift.
		f.texts[nvmeTestNamespace+"/nsid"] = "4294967295\n"
		drift, err := proveNVMe(context.Background(), device, f)
		if err != nil || drift == got || drift.NamespaceID != "4294967295" {
			t.Fatalf("namespace ID drift lost: %+v, %v", drift, err)
		}
	}
}

func nvmeReject(t *testing.T, f *nvmeFake, device string) {
	t.Helper()
	got, err := proveNVMe(context.Background(), device, f)
	if !errors.Is(err, ErrBacking) || got != (nvmeProof{}) || f.calls > 40 {
		t.Fatalf("got %+v, %v, calls %d; want zero proof and ErrBacking", got, err, f.calls)
	}
}

func TestNVMeInvalidDevice(t *testing.T) {
	for _, device := range []string{"", "0:1", "0259:0", "259:00", "259:-1", "+259:0", "259:0\n", "259:0:1", "4294967296:0", "259:4294967296", "../259:0"} {
		t.Run(device, func(t *testing.T) {
			f, _, _ := nvmeFixture(false)
			nvmeReject(t, f, device)
			if f.calls != 0 {
				t.Fatal("invalid device reached metadata reader")
			}
		})
	}
}

func TestNVMeUnsupportedTopology(t *testing.T) {
	for _, topology := range []string{
		"devices/virtual/block/nvme0n1", "devices/virtual/nvme-subsystem/nvme-subsys0/nvme0n1",
		"devices/virtual/nvme-fabrics/ctl/nvme/nvme0/nvme0n1",
		"devices/pci0000:00/0000:00:01.0/virtio0/block/nvme0n1",
		"devices/virtual/block/dm-0", "devices/virtual/block/md0", "devices/virtual/block/loop0",
		"devices/pci0000:00/nvme/nvme0/nvme0n1",
		"devices/pci0000:00/0000:00:01.0/nvme/nvme0/nvme1n1",
		"devices/pci0000:00/0000:00:01.0/nvme/nvme0/nvme0c0n1",
		"devices/pci0000:00/0000:00:20.0/nvme/nvme0/nvme0n1",
		"devices/pci0000:00/0000:00:01.8/nvme/nvme0/nvme0n1",
		"devices/pci0000:01/0000:00:01.0/nvme/nvme0/nvme0n1",
		"devices/pci0000:00/0000:00:01.0/0001:01:00.0/nvme/nvme0/nvme0n1",
		"/" + nvmeTestNamespace, "../" + nvmeTestNamespace,
		nvmeTestController + "/../nvme0/nvme0n1", nvmeTestNamespace + "/",
	} {
		t.Run(topology, func(t *testing.T) {
			f, device, _ := nvmeFixture(false)
			f.links["dev/block/"+device] = topology
			f.texts[topology+"/dev"] = device
			nvmeReject(t, f, device)
		})
	}
}

func TestNVMeContradictions(t *testing.T) {
	for name, mutate := range map[string]func(*nvmeFake){
		"root device":          func(f *nvmeFake) { f.texts[nvmeTestNamespace+"/dev"] = "259:9" },
		"namespace subsystem":  func(f *nvmeFake) { f.links[nvmeTestNamespace+"/subsystem"] = "class/nvme" },
		"namespace controller": func(f *nvmeFake) { f.links[nvmeTestNamespace+"/device"] = nvmeTestController + "1" },
		"controller subsystem": func(f *nvmeFake) { f.links[nvmeTestController+"/subsystem"] = "class/block" },
		"controller pci":       func(f *nvmeFake) { f.links[nvmeTestController+"/device"] = path.Dir(nvmeTestPCI) },
		"pci subsystem":        func(f *nvmeFake) { f.links[nvmeTestPCI+"/subsystem"] = "bus/virtio" },
		"driver":               func(f *nvmeFake) { f.links[nvmeTestPCI+"/driver"] = "bus/pci/drivers/vfio-pci" },
		"state":                func(f *nvmeFake) { f.texts[nvmeTestController+"/state"] = "dead" },
		"fabric":               func(f *nvmeFake) { f.texts[nvmeTestController+"/transport"] = "tcp" },
		"rdma":                 func(f *nvmeFake) { f.texts[nvmeTestController+"/transport"] = "rdma" },
		"address":              func(f *nvmeFake) { f.texts[nvmeTestController+"/address"] = "0000:02:00.0" },
		"pci class":            func(f *nvmeFake) { f.texts[nvmeTestPCI+"/class"] = "0x010801" },
		"stacked namespace":    func(f *nvmeFake) { f.empty[nvmeTestNamespace+"/slaves"] = errors.New("not empty") },
	} {
		t.Run(name, func(t *testing.T) {
			f, device, _ := nvmeFixture(false)
			mutate(f)
			nvmeReject(t, f, device)
		})
	}
}

func TestNVMePartitionContradictions(t *testing.T) {
	for name, mutate := range map[string]func(*nvmeFake){
		"missing partition evidence": func(f *nvmeFake) { delete(f.texts, nvmeTestPartition+"/partition") },
		"wrong number":               func(f *nvmeFake) { f.texts[nvmeTestPartition+"/partition"] = "3" },
		"zero number":                func(f *nvmeFake) { f.texts[nvmeTestPartition+"/partition"] = "0" },
		"noncanonical number":        func(f *nvmeFake) { f.texts[nvmeTestPartition+"/partition"] = "02" },
		"root mismatch":              func(f *nvmeFake) { f.texts[nvmeTestPartition+"/dev"] = "259:3" },
		"parent same device":         func(f *nvmeFake) { f.texts[nvmeTestNamespace+"/dev"] = "259:2" },
		"parent invalid device":      func(f *nvmeFake) { f.texts[nvmeTestNamespace+"/dev"] = "0259:0" },
		"parent is partition":        func(f *nvmeFake) { f.texts[nvmeTestNamespace+"/partition"] = "1" },
		"selected subsystem":         func(f *nvmeFake) { f.links[nvmeTestPartition+"/subsystem"] = "class/nvme" },
		"parent misbind": func(f *nvmeFake) {
			wrong := nvmeTestController + "/nvme0n2/nvme0n1p2"
			f.links["dev/block/259:2"] = wrong
			f.texts[wrong+"/dev"], f.texts[wrong+"/partition"] = "259:2", "2"
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, device, _ := nvmeFixture(true)
			mutate(f)
			nvmeReject(t, f, device)
		})
	}
}

func TestNVMeMissingPositiveEvidence(t *testing.T) {
	// The convincing names remain intact while each mandatory piece of
	// evidence is removed in turn. All queries are in-memory fake lookups.
	base, _, _ := nvmeFixture(true)
	for p := range base.links {
		t.Run("link/"+p, func(t *testing.T) {
			f, device, _ := nvmeFixture(true)
			delete(f.links, p)
			nvmeReject(t, f, device)
		})
	}
	for p := range base.texts {
		t.Run("text/"+p, func(t *testing.T) {
			f, device, _ := nvmeFixture(true)
			delete(f.texts, p)
			nvmeReject(t, f, device)
		})
	}
	f, device, _ := nvmeFixture(false)
	delete(f.empty, nvmeTestNamespace+"/slaves")
	nvmeReject(t, f, device)
}

func TestNVMeMalformedAttributes(t *testing.T) {
	for _, p := range []string{nvmeTestNamespace + "/nsid", nvmeTestNamespace + "/dev", nvmeTestController + "/state", nvmeTestController + "/transport", nvmeTestController + "/address", nvmeTestPCI + "/class"} {
		for _, value := range []string{"", "\n", " ", "0", "01", "-1", "+1", "4294967296", "1\n\n", "1\x00", "1\r\n", strings.Repeat("x", 129)} {
			t.Run(p+"/"+value, func(t *testing.T) {
				f, device, _ := nvmeFixture(false)
				f.texts[p] = value
				nvmeReject(t, f, device)
			})
		}
	}
	for _, value := range []string{"pci", "pcieX", "liv", "0x01080", "0X010802", "0000:01:00.", "pcie\nextra"} {
		f, device, _ := nvmeFixture(false)
		p := nvmeTestController + "/transport"
		if strings.HasPrefix(value, "0") {
			p = nvmeTestPCI + "/class"
		}
		f.texts[p] = value
		nvmeReject(t, f, device)
	}
}

func TestNVMeCancellationAndReaderErrors(t *testing.T) {
	for _, partition := range []bool{false, true} {
		base, device, _ := nvmeFixture(partition)
		if _, err := proveNVMe(context.Background(), device, base); err != nil {
			t.Fatal(err)
		}
		for cancelAt := 0; cancelAt <= base.calls; cancelAt++ {
			f, _, _ := nvmeFixture(partition)
			ctx, cancel := context.WithCancel(context.Background())
			if cancelAt == 0 {
				cancel()
			}
			f.after = func(n int) {
				if n == cancelAt {
					cancel()
				}
			}
			got, err := proveNVMe(ctx, device, f)
			cancel()
			if !errors.Is(err, context.Canceled) || got != (nvmeProof{}) || f.calls != cancelAt {
				t.Fatalf("cancel at %d: %+v, %v, calls %d", cancelAt, got, err, f.calls)
			}
		}
	}
	for _, cause := range []error{ErrIO, ErrLimit, os.ErrPermission} {
		for _, p := range []string{"read:" + nvmeTestNamespace + "/partition", "resolve:" + nvmeTestNamespace + "/device", "empty:" + nvmeTestNamespace + "/slaves"} {
			f, device, _ := nvmeFixture(false)
			f.fail[p] = cause
			got, err := proveNVMe(context.Background(), device, f)
			if got != (nvmeProof{}) || !errors.Is(err, ErrBacking) || !errors.Is(err, cause) {
				t.Fatalf("reader error lost: %+v, %v; want %v", got, err, cause)
			}
		}
	}
}
