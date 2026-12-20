package worktree

import "testing"

func TestReconciliationExistingReservationBoundaries(t *testing.T) {
	// Exercise the actual accounting without allocating a full record-count
	// fixture. Equality is legal for an existing reserved slot, not fresh +1
	// admission. Registry and preferences always reserve their fixed maxima.
	const controls = MaxReceiptBytes - maxPlacementPreferencesBytes
	retained := int((MaxLifecycleMetadata - MaxRegistryBytes - maxPlacementPreferencesBytes - controls) / MaxReceiptBytes)
	if !preferencesReservationFits(retained, MaxActiveRecords, controls, false) {
		t.Fatal("exact total/active reservation boundary refused")
	}
	if preferencesReservationFits(retained, MaxActiveRecords, controls+1, false) {
		t.Fatal("one byte over aggregate reservation accepted")
	}
	if preferencesReservationFits(retained, MaxActiveRecords, controls+maxPlacementPreferencesBytes, false) {
		t.Fatal("preference reserve was omitted from aggregate accounting")
	}
	if preferencesReservationFits(retained+1, MaxActiveRecords, controls, false) {
		t.Fatal("extra retained slot bypassed aggregate accounting")
	}
	if preferencesReservationFits(retained, MaxActiveRecords+1, controls, false) {
		t.Fatal("extra active slot bypassed active accounting")
	}
	for _, bad := range [][2]int{{-1, 0}, {0, -1}, {1, 2}, {MaxReceiptRecords + 1, 0}} {
		if reconciliationReservationFits(bad[0], bad[1], 0) {
			t.Fatalf("invalid reservation accepted: %v", bad)
		}
	}
	if reconciliationReservationFits(1, 1, -1) {
		t.Fatal("negative control-byte count accepted")
	}
}

func TestRegistryPreferenceReservationBoundary(t *testing.T) {
	const controls = MaxReceiptBytes - maxPlacementPreferencesBytes - MaxUIPreferencesBytes
	retained := int((MaxLifecycleMetadata - MaxRegistryBytes - maxPlacementPreferencesBytes - MaxUIPreferencesBytes - controls) / MaxReceiptBytes)
	r := NewRegistry(&Owner{manifest: StateFile{Data: make([]byte, controls)}})
	s := RegistryState{Entries: []CheckoutRegistration{}}
	records := make([]Receipt, retained)
	if err := r.reserve(s, records, ""); err != nil {
		t.Fatal("exact registry aggregate reservation boundary refused", err)
	}
	r.owner.manifest.Data = append(r.owner.manifest.Data, 0)
	if err := r.reserve(s, records, ""); err != ErrCapacityExceeded {
		t.Fatal("registry accepted one byte over preference-inclusive reservation", err)
	}
	r.owner.manifest.Data = make([]byte, controls+maxPlacementPreferencesBytes)
	if err := r.reserve(s, records, ""); err != ErrCapacityExceeded {
		t.Fatal("registry omitted fixed preference reservation", err)
	}
	if len(records) != retained || len(s.Entries) != 0 {
		t.Fatal("capacity refusal evicted retained state")
	}
}

func TestPreferencesNewAndLegacyReservationMigrationBoundary(t *testing.T) {
	const retained = 959
	const oldSlack = MaxReceiptBytes - maxPlacementPreferencesBytes
	if !preferencesReservationFits(retained, MaxActiveRecords, oldSlack, false) {
		t.Fatal("legacy exact boundary stranded")
	}
	if reconciliationReservationFits(retained, MaxActiveRecords, oldSlack) {
		t.Fatal("new admission omitted additional UI reserve")
	}
	if !reconciliationReservationFits(retained, MaxActiveRecords, 0) {
		t.Fatal("new exact boundary refused")
	}
	if reconciliationReservationFits(retained, MaxActiveRecords, 1) {
		t.Fatal("new boundary accepted one extra control byte")
	}
	if !reconciliationReservationFits(retained-1, MaxActiveRecords, MaxReceiptBytes) {
		t.Fatal("new reservation with one less slot refused equality")
	}
	if reconciliationReservationFits(retained-1, MaxActiveRecords, MaxReceiptBytes+1) {
		t.Fatal("new reservation with one less slot accepted overflow")
	}
}
