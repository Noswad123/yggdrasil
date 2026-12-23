package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"reflect"
	"runtime"
	"sort"
	"strings"
	"testing"
)

func diskTestString(s string) string {
	var b bytes.Buffer
	_ = xml.EscapeText(&b, []byte(s))
	return "<string>" + b.String() + "</string>"
}

// Values are synthetic XML fragments, not host metadata.
func diskTestDict(values map[string]string) string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var b strings.Builder
	b.WriteString("<dict>")
	for _, key := range keys {
		b.WriteString("<key>" + key + "</key>" + values[key])
	}
	b.WriteString("</dict>")
	return b.String()
}

func diskTestPlist(body string) []byte {
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>` +
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` +
		`<plist version="1.0">` + body + `</plist>`)
}

func diskTestWhole(id string) map[string]string {
	return map[string]string{
		"DeviceIdentifier":  diskTestString(id),
		"WholeDisk":         "<true/>",
		"VirtualOrPhysical": diskTestString("Physical"),
		"BusProtocol":       diskTestString("PCI-Express"),
		"DiskImage":         "<false/>",
	}
}

func diskTestFixtures(fs string) map[string][]byte {
	volume := map[string]string{
		"MountPoint":       diskTestString("/cache"),
		"DeviceIdentifier": diskTestString("disk3s1"),
		"ParentWholeDisk":  diskTestString("disk1"),
	}
	responses := map[string][]byte{
		"info -plist disk1": diskTestPlist(diskTestDict(diskTestWhole("disk1"))),
		"info -plist disk2": diskTestPlist(diskTestDict(diskTestWhole("disk2"))),
	}
	if fs == "apfs" {
		volume["APFSContainerReference"] = diskTestString("disk3")
		stores := "<array>"
		for _, id := range []string{"disk2s2", "disk1s2", "disk1s3"} {
			stores += diskTestDict(map[string]string{"DeviceIdentifier": diskTestString(id)})
			parent := "disk1"
			if id == "disk2s2" {
				parent = "disk2"
			}
			responses["info -plist "+id] = diskTestPlist(diskTestDict(map[string]string{
				"DeviceIdentifier": diskTestString(id),
				"ParentWholeDisk":  diskTestString(parent),
			}))
		}
		stores += "</array>"
		responses["apfs list -plist disk3"] = diskTestPlist(diskTestDict(map[string]string{
			"Containers": "<array>" + diskTestDict(map[string]string{
				"ContainerReference": diskTestString("disk3"),
				"PhysicalStores":     stores,
			}) + "</array>",
		}))
	}
	responses["info -plist /cache"] = diskTestPlist(diskTestDict(volume))
	return responses
}

func diskTestQuery(t *testing.T, responses map[string][]byte, calls *[]string) diskQuery {
	t.Helper()
	return func(ctx context.Context, args ...string) ([]byte, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		key := strings.Join(args, " ")
		*calls = append(*calls, key)
		if len(*calls) > 19 {
			t.Fatal("query bound exceeded")
		}
		data, ok := responses[key]
		if !ok {
			return nil, errors.New("unexpected synthetic query")
		}
		return data, nil
	}
}

func TestDiskPhysicalProof(t *testing.T) {
	for _, fs := range []string{"apfs", "hfs"} {
		t.Run(fs, func(t *testing.T) {
			var calls []string
			got, err := verifyDiskMetadata(context.Background(), fs, "/cache", diskTestQuery(t, diskTestFixtures(fs), &calls))
			if err != nil {
				t.Fatal(err)
			}
			want := diskInfo{Filesystem: fs, Mount: "/cache", PhysicalDisks: []string{"disk1"}}
			wantCalls := 2
			if fs == "apfs" {
				want.PhysicalDisks = []string{"disk1", "disk2"}
				wantCalls = 7
			}
			if !reflect.DeepEqual(got, want) || len(calls) != wantCalls {
				t.Fatalf("got %+v, queries %v; want %+v (%d queries)", got, calls, want, wantCalls)
			}
		})
	}
}

func diskTestNativeAppleFabric(fs string) map[string][]byte {
	// Matches the reported native fields, not a machine-specific production rule:
	// disk0, WholeDisk=true, Apple Fabric, VirtualOrPhysical=Unknown; the
	// independent physical inventory includes disk0 and an unrelated disk4.
	volume := map[string]string{"MountPoint": diskTestString("/cache"),
		"DeviceIdentifier": diskTestString("disk0s2"), "ParentWholeDisk": diskTestString("disk0")}
	whole := diskTestWhole("disk0")
	whole["BusProtocol"] = diskTestString("Apple Fabric")
	whole["VirtualOrPhysical"] = diskTestString("Unknown")
	responses := map[string][]byte{
		"info -plist disk0": diskTestPlist(diskTestDict(whole)),
		"list -plist physical": diskTestPlist(diskTestDict(map[string]string{
			"WholeDisks": "<array>" + diskTestString("disk0") + diskTestString("disk4") + "</array>"})),
	}
	if fs == "apfs" {
		volume["DeviceIdentifier"] = diskTestString("disk3s1")
		volume["APFSContainerReference"] = diskTestString("disk3")
		responses["apfs list -plist disk3"] = diskTestPlist(diskTestDict(map[string]string{
			"Containers": "<array>" + diskTestDict(map[string]string{"ContainerReference": diskTestString("disk3"),
				"PhysicalStores": "<array>" + diskTestDict(map[string]string{"DeviceIdentifier": diskTestString("disk0s2")}) + "</array>"}) + "</array>"}))
		responses["info -plist disk0s2"] = diskTestPlist(diskTestDict(map[string]string{
			"DeviceIdentifier": diskTestString("disk0s2"), "ParentWholeDisk": diskTestString("disk0"),
			"VirtualOrPhysical": diskTestString("Unknown")}))
	}
	responses["info -plist /cache"] = diskTestPlist(diskTestDict(volume))
	return responses
}

func TestDiskNativeAppleFabricNeedsPhysicalInventory(t *testing.T) {
	for _, fs := range []string{"apfs", "hfs"} {
		t.Run(fs, func(t *testing.T) {
			responses := diskTestNativeAppleFabric(fs)
			var calls []string
			got, err := verifyDiskMetadata(context.Background(), fs, "/cache", diskTestQuery(t, responses, &calls))
			if err != nil || !reflect.DeepEqual(got, diskInfo{Filesystem: fs, Mount: "/cache", PhysicalDisks: []string{"disk0"}}) {
				t.Fatalf("native schema refused: %+v %v", got, err)
			}
			count := 0
			for _, call := range calls {
				if call == "list -plist physical" {
					count++
				}
				if strings.Contains(call, "disk4") {
					t.Fatal("unrelated physical disk details queried")
				}
			}
			if count != 1 {
				t.Fatalf("physical inventory must be bounded/cached once: %v", calls)
			}
		})
	}
	// Legacy typed Whole remains understood but cannot contradict WholeDisk.
	for _, variant := range []string{"legacy", "consistent", "contradictory", "missing", "string", "integer"} {
		t.Run(variant, func(t *testing.T) {
			responses := diskTestFixtures("hfs")
			whole := diskTestWhole("disk1")
			switch variant {
			case "legacy":
				delete(whole, "WholeDisk")
				whole["Whole"] = "<true/>"
			case "consistent":
				whole["Whole"] = "<true/>"
			case "contradictory":
				whole["Whole"] = "<false/>"
			case "missing":
				delete(whole, "WholeDisk")
			case "string":
				whole["WholeDisk"] = diskTestString("true")
			case "integer":
				whole["WholeDisk"] = "<integer>1</integer>"
			}
			responses["info -plist disk1"] = diskTestPlist(diskTestDict(whole))
			var calls []string
			_, err := verifyDiskMetadata(context.Background(), "hfs", "/cache", diskTestQuery(t, responses, &calls))
			if (err == nil) != (variant == "legacy" || variant == "consistent") {
				t.Fatalf("whole flag %s: %v", variant, err)
			}
		})
	}
}

func TestDiskUnknownClassificationRefusesUnprovenInventory(t *testing.T) {
	for _, kind := range []string{"query-error", "empty", "wrong-type", "bad-member", "partition", "invalid-selector", "duplicate", "absent", "too-many", "malformed", "oversize", "virtual-even-listed", "wrong-class-type", "missing-class", "image-even-listed", "RAM-even-listed"} {
		t.Run(kind, func(t *testing.T) {
			responses := diskTestNativeAppleFabric("apfs")
			array := "<array>" + diskTestString("disk0") + "</array>"
			switch kind {
			case "empty":
				array = "<array/>"
			case "wrong-type":
				array = diskTestString("disk0")
			case "bad-member":
				array = "<array><true/></array>"
			case "partition":
				array = "<array>" + diskTestString("disk0s2") + "</array>"
			case "invalid-selector":
				array = "<array>" + diskTestString("disk0;bad") + "</array>"
			case "duplicate":
				array = "<array>" + diskTestString("disk0") + diskTestString("disk0") + "</array>"
			case "absent":
				array = "<array>" + diskTestString("disk4") + "</array>"
			case "too-many":
				array = "<array>"
				for i := 0; i < 65; i++ {
					array += diskTestString(fmt.Sprintf("disk%d", i))
				}
				array += "</array>"
			}
			responses["list -plist physical"] = diskTestPlist(diskTestDict(map[string]string{"WholeDisks": array}))
			if kind == "query-error" {
				delete(responses, "list -plist physical")
			}
			if kind == "malformed" {
				responses["list -plist physical"] = []byte("<broken>")
			}
			if kind == "oversize" {
				responses["list -plist physical"] = bytes.Repeat([]byte(" "), diskPlistLimit+1)
			}
			if strings.Contains(kind, "even-listed") || kind == "wrong-class-type" || kind == "missing-class" {
				whole := diskTestWhole("disk0")
				whole["BusProtocol"] = diskTestString("Apple Fabric")
				whole["VirtualOrPhysical"] = diskTestString("Unknown")
				switch kind {
				case "virtual-even-listed":
					whole["VirtualOrPhysical"] = diskTestString("Virtual")
				case "wrong-class-type":
					whole["VirtualOrPhysical"] = "<true/>"
				case "missing-class":
					delete(whole, "VirtualOrPhysical")
				case "image-even-listed":
					whole["DiskImage"] = "<true/>"
				case "RAM-even-listed":
					whole["BusProtocol"] = diskTestString("RAM Disk")
				}
				responses["info -plist disk0"] = diskTestPlist(diskTestDict(whole))
			}
			var calls []string
			got, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls))
			if err == nil || !reflect.DeepEqual(got, diskInfo{}) {
				t.Fatalf("unproven inventory %s accepted: %+v %v", kind, got, err)
			}
		})
	}
}

func TestDiskPhysicalInventoryBoundAndReuse(t *testing.T) {
	t.Run("multiple selected wholes share one inventory", func(t *testing.T) {
		responses := diskTestFixtures("apfs")
		for _, id := range []string{"disk1", "disk2"} {
			whole := diskTestWhole(id)
			whole["VirtualOrPhysical"] = diskTestString("Unknown")
			responses["info -plist "+id] = diskTestPlist(diskTestDict(whole))
		}
		responses["list -plist physical"] = diskTestPlist(diskTestDict(map[string]string{"WholeDisks": "<array>" + diskTestString("disk1") + diskTestString("disk2") + diskTestString("disk4") + "</array>"}))
		var calls []string
		got, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls))
		if err != nil || !reflect.DeepEqual(got.PhysicalDisks, []string{"disk1", "disk2"}) {
			t.Fatalf("selected wholes: %+v %v", got, err)
		}
		count := 0
		for _, call := range calls {
			if call == "list -plist physical" {
				count++
			}
			if strings.Contains(call, "disk4") {
				t.Fatal("unrelated disk details queried")
			}
		}
		if count != 1 || len(calls) != 8 {
			t.Fatalf("uncached/unbounded inventory: %v", calls)
		}
	})
	t.Run("exact physical inventory bound", func(t *testing.T) {
		responses := diskTestNativeAppleFabric("hfs")
		array := "<array>"
		for i := 0; i < diskPhysicalListLimit; i++ {
			array += diskTestString(fmt.Sprintf("disk%d", i))
		}
		array += "</array>"
		responses["list -plist physical"] = diskTestPlist(diskTestDict(map[string]string{"WholeDisks": array}))
		var calls []string
		if _, err := verifyDiskMetadata(context.Background(), "hfs", "/cache", diskTestQuery(t, responses, &calls)); err != nil {
			t.Fatal(err)
		}
	})
}

func TestDiskUnknownStoreRequiresInventoryForPhysicalParent(t *testing.T) {
	for _, later := range []bool{false, true} {
		t.Run(fmt.Sprintf("later-store-%t", later), func(t *testing.T) {
			responses := diskTestFixtures("apfs")
			store, parent := "disk2s2", "disk2"
			if later {
				store, parent = "disk1s3", "disk1"
			}
			responses["info -plist "+store] = diskTestPlist(diskTestDict(map[string]string{
				"DeviceIdentifier": diskTestString(store), "ParentWholeDisk": diskTestString(parent),
				"VirtualOrPhysical": diskTestString("Unknown")}))
			// Both whole-disk info records claim Physical, but the selected ambiguous
			// store must still prove its own parent membership, including on reuse.
			responses["list -plist physical"] = diskTestPlist(diskTestDict(map[string]string{"WholeDisks": "<array>" + diskTestString("disk4") + "</array>"}))
			var calls []string
			got, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls))
			if err == nil || !reflect.DeepEqual(got, diskInfo{}) {
				t.Fatalf("ambiguous store parent not listed: %+v %v", got, err)
			}
			count := 0
			for _, call := range calls {
				if call == "list -plist physical" {
					count++
				}
			}
			if count != 1 {
				t.Fatalf("missing physical-store classification query: %v", calls)
			}
		})
	}
}

func TestDiskRejectWholeWithoutProof(t *testing.T) {
	cases := []struct {
		name  string
		key   string
		value string
	}{
		{"missing physical", "VirtualOrPhysical", ""},
		{"virtual", "VirtualOrPhysical", diskTestString("Virtual")},
		{"image flag", "DiskImage", "<true/>"},
		{"ambiguous image flag", "DiskImage", diskTestString("false")},
		{"image protocol", "BusProtocol", diskTestString("Disk Image")},
		{"virtual protocol", "BusProtocol", diskTestString("Virtual")},
		{"RAM protocol", "BusProtocol", diskTestString("RAM Disk")},
		{"missing protocol", "BusProtocol", ""},
		{"legacy Protocol only", "BusProtocol", ""},
		{"empty protocol", "BusProtocol", diskTestString("")},
		{"wrong protocol type", "BusProtocol", "<true/>"},
		{"not whole", "WholeDisk", "<false/>"},
		{"wrong boolean type", "WholeDisk", diskTestString("true")},
		{"wrong identity", "DeviceIdentifier", diskTestString("disk9")},
	}
	for _, fs := range []string{"hfs", "apfs"} {
		for _, tc := range cases {
			t.Run(fs+"/"+tc.name, func(t *testing.T) {
				responses := diskTestFixtures(fs)
				whole := diskTestWhole("disk1")
				if tc.value == "" {
					delete(whole, tc.key)
				} else {
					whole[tc.key] = tc.value
				}
				if tc.name == "legacy Protocol only" {
					whole["Protocol"] = diskTestString("PCI-Express")
				}
				responses["info -plist disk1"] = diskTestPlist(diskTestDict(whole))
				var calls []string
				got, err := verifyDiskMetadata(context.Background(), fs, "/cache", diskTestQuery(t, responses, &calls))
				if err == nil || !reflect.DeepEqual(got, diskInfo{}) {
					t.Fatalf("unproven disk accepted: %+v, %v", got, err)
				}
			})
		}
	}
}

func TestDiskRejectAPFSSchemaAndSelectors(t *testing.T) {
	store := func(id string) string {
		return diskTestDict(map[string]string{"DeviceIdentifier": diskTestString(id)})
	}
	cases := []struct {
		name      string
		container string
		stores    string
	}{
		{"wrong container", "disk4", "<array>" + store("disk1s2") + "</array>"},
		{"missing stores", "disk3", "<array/>"},
		{"invalid selector", "disk3", "<array>" + store("disk1s2;bad") + "</array>"},
		{"path selector", "disk3", "<array>" + store("/dev/disk1s2") + "</array>"},
		{"option selector", "disk3", "<array>" + store("-all") + "</array>"},
		{"duplicate stores", "disk3", "<array>" + store("disk1s2") + store("disk1s2") + "</array>"},
		{"too many stores", "disk3", "<array>" + strings.Repeat(store("disk1s2"), 9) + "</array>"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses := diskTestFixtures("apfs")
			responses["apfs list -plist disk3"] = diskTestPlist(diskTestDict(map[string]string{
				"Containers": "<array>" + diskTestDict(map[string]string{
					"ContainerReference": diskTestString(tc.container),
					"PhysicalStores":     tc.stores,
				}) + "</array>",
			}))
			var calls []string
			if _, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls)); err == nil {
				t.Fatal("invalid APFS proof accepted")
			}
		})
	}
	for _, parent := range []string{"", "disk1s2", "../disk1", "disk1\n", "disk1;bad"} {
		t.Run("parent/"+parent, func(t *testing.T) {
			responses := diskTestFixtures("apfs")
			responses["info -plist disk2s2"] = diskTestPlist(diskTestDict(map[string]string{
				"DeviceIdentifier": diskTestString("disk2s2"),
				"ParentWholeDisk":  diskTestString(parent),
			}))
			var calls []string
			if _, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls)); err == nil {
				t.Fatal("invalid whole disk selector accepted")
			}
			if len(calls) != 3 {
				t.Fatalf("invalid selector reached query: %v", calls)
			}
		})
	}
}

func TestDiskRejectBeforeQuery(t *testing.T) {
	query := func(context.Context, ...string) ([]byte, error) {
		t.Fatal("query must not run")
		return nil, nil
	}
	for _, fs := range []string{"tmpfs", "ramfs", "devfs", "nfs", "ext4", ""} {
		if _, err := verifyDiskMetadata(context.Background(), fs, "/cache", query); err == nil {
			t.Fatalf("unsupported filesystem %q accepted", fs)
		}
	}
	for _, mount := range []string{"", "relative", "/cache/../cache", "/cache/", "/cache\x00"} {
		if _, err := verifyDiskMetadata(context.Background(), "apfs", mount, query); err == nil {
			t.Fatalf("invalid mount %q accepted", mount)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := verifyDiskMetadata(ctx, "apfs", "/cache", query); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancellation lost: %v", err)
	}
}

func TestDiskQueryErrorsAreRedacted(t *testing.T) {
	secret := "synthetic-private-volume-serial"
	query := func(context.Context, ...string) ([]byte, error) {
		return []byte(secret), errors.New(secret)
	}
	_, err := verifyDiskMetadata(context.Background(), "hfs", "/cache", query)
	if err == nil || strings.Contains(err.Error(), secret) {
		t.Fatalf("query error not safely refused: %v", err)
	}
}

func TestDiskIntermediateFailures(t *testing.T) {
	for _, key := range []string{
		"info -plist /cache",
		"apfs list -plist disk3",
		"info -plist disk2s2",
		"info -plist disk2",
	} {
		for _, malformed := range []bool{false, true} {
			t.Run(key+map[bool]string{false: "/query", true: "/xml"}[malformed], func(t *testing.T) {
				responses := diskTestFixtures("apfs")
				if malformed {
					responses[key] = []byte("<broken-private-data>")
				} else {
					delete(responses, key)
				}
				var calls []string
				got, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls))
				if err == nil || !reflect.DeepEqual(got, diskInfo{}) || strings.Contains(err.Error(), "private-data") {
					t.Fatalf("intermediate failure not safely refused: %+v, %v", got, err)
				}
			})
		}
	}
}

func TestDiskVolumeAndStoreIdentity(t *testing.T) {
	cases := []struct {
		name   string
		query  string
		values map[string]string
	}{
		{"mount mismatch", "info -plist /cache", map[string]string{
			"MountPoint": diskTestString("/other"), "DeviceIdentifier": diskTestString("disk3s1"),
		}},
		{"invalid volume selector", "info -plist /cache", map[string]string{
			"MountPoint": diskTestString("/cache"), "DeviceIdentifier": diskTestString("/dev/disk3s1"),
		}},
		{"invalid container selector", "info -plist /cache", map[string]string{
			"MountPoint": diskTestString("/cache"), "DeviceIdentifier": diskTestString("disk3s1"),
			"APFSContainerReference": diskTestString("disk3s1"),
		}},
		{"store mismatch", "info -plist disk2s2", map[string]string{
			"DeviceIdentifier": diskTestString("disk9s2"), "ParentWholeDisk": diskTestString("disk2"),
		}},
		{"store image", "info -plist disk2s2", map[string]string{
			"DeviceIdentifier": diskTestString("disk2s2"), "ParentWholeDisk": diskTestString("disk2"),
			"DiskImage": "<true/>",
		}},
		{"store virtual", "info -plist disk2s2", map[string]string{
			"DeviceIdentifier": diskTestString("disk2s2"), "ParentWholeDisk": diskTestString("disk2"),
			"VirtualOrPhysical": diskTestString("Virtual"),
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			responses := diskTestFixtures("apfs")
			responses[tc.query] = diskTestPlist(diskTestDict(tc.values))
			var calls []string
			if _, err := verifyDiskMetadata(context.Background(), "apfs", "/cache", diskTestQuery(t, responses, &calls)); err == nil {
				t.Fatal("ambiguous volume/store accepted")
			}
		})
	}
}

func TestDiskPlistBoundsAndStructure(t *testing.T) {
	valid := diskTestPlist(diskTestDict(map[string]string{
		"Unrelated": "<array><integer>123</integer><real>1.2</real><data>AA==</data><date>2026-01-01T00:00:00Z</date></array>",
	}))
	if _, err := parseDiskPlist(valid); err != nil {
		t.Fatalf("ordinary unrelated values refused: %v", err)
	}
	cases := map[string][]byte{
		"empty":         nil,
		"oversize":      []byte(strings.Repeat(" ", diskPlistLimit+1)),
		"malformed":     []byte(`<plist version="1.0"><dict></plist>`),
		"depth":         diskTestPlist(`<dict><key>x</key>` + strings.Repeat("<array>", diskDepthLimit+1) + strings.Repeat("</array>", diskDepthLimit+1) + `</dict>`),
		"nodes":         diskTestPlist(`<dict><key>x</key><array>` + strings.Repeat("<true/>", diskNodeLimit) + `</array></dict>`),
		"duplicate":     diskTestPlist(`<dict><key>x</key><true/><key>x</key><false/></dict>`),
		"nested scalar": diskTestPlist(`<dict><key>x</key><string><true/></string></dict>`),
		"unknown value": diskTestPlist(`<dict><key>x</key><object/></dict>`),
		"entity":        []byte(`<!DOCTYPE plist [<!ENTITY x "bad">]><plist version="1.0"><dict/></plist>`),
		"trailing":      append(diskTestPlist(`<dict/>`), []byte(`<dict/>`)...),
		"namespace":     []byte(`<plist xmlns="urn:bad" version="1.0"><dict/></plist>`),
	}
	for name, input := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := parseDiskPlist(input); err == nil {
				t.Fatal("invalid or unbounded plist accepted")
			}
		})
	}
}

func TestOtherPlatformRefusesWithoutHostAccess(t *testing.T) {
	if runtime.GOOS == "darwin" {
		t.Skip("non-Darwin stubs only; never probe the host in unit tests")
	}
	if _, err := probePlatform(context.Background()); err == nil {
		t.Fatal("non-Darwin platform accepted")
	}
	if _, err := verifyDisk(context.Background(), "/nonexistent/synthetic-fixture"); err == nil {
		t.Fatal("non-Darwin disk accepted")
	}
}
