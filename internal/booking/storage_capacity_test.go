package booking

import (
	"errors"
	"testing"
	"time"

	"arcticexpress/internal/domain"
	"arcticexpress/internal/storage"
)

// dgBookingToDocs drives a battery booking up to the docs-submitted state so
// that the next step is the terminal's storage verification.
func (e *testEnv) dgBookingToDocs(t *testing.T, v *domain.Voyage, owner, container string) *domain.Booking {
	t.Helper()
	b, err := e.booking.Create(CreateBookingRequest{
		IdempotencyKey: container,
		CargoOwnerID:   owner,
		VoyageID:       v.ID,
		ContainerID:    container,
		Cargo:          batteryCargo(domain.PortRotterdam),
	})
	if err != nil {
		t.Fatalf("create %s: %v", container, err)
	}
	cert := &domain.DangerousGoodsCertificate{
		ID:        "DGC-" + container,
		UNNumber:  "UN3480",
		IssuedAt:  e.clock.Now().Add(-24 * time.Hour),
		ExpiresAt: e.clock.Now().Add(30 * 24 * time.Hour),
	}
	pack := &domain.PackingList{Items: []domain.PackingItem{{Description: "battery", Quantity: 1, WeightKg: 1000}}}
	if _, err := e.booking.SubmitDocuments(SubmitDocumentsRequest{
		BookingID: b.ID, ForwarderID: "FWD-1", DGCert: cert, PackingList: pack,
	}); err != nil {
		t.Fatalf("submit docs %s: %v", container, err)
	}
	return b
}

func usedAndAvailable(t *testing.T, e *testEnv, slID string) (int, int) {
	t.Helper()
	sl, err := e.storage.Get(slID)
	if err != nil {
		t.Fatalf("get storage: %v", err)
	}
	return sl.UsedSlots(), sl.AvailableSlots()
}

// TestStorageReservationOccupiesSlot asserts a tentative DG reservation counts
// against the location's capacity straight away.
func TestStorageReservationOccupiesSlot(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 4, 4)
	sl := e.seedStorage(t, 1)

	b := e.dgBookingToDocs(t, v, "OWNER-1", "CNTR-1")
	if _, err := e.booking.VerifyStorage(b.ID, sl.ID); err != nil {
		t.Fatalf("verify storage: %v", err)
	}

	used, available := usedAndAvailable(t, e, sl.ID)
	if used != 1 {
		t.Fatalf("used slots = %d, want 1 after one reservation", used)
	}
	if available != 0 {
		t.Fatalf("available slots = %d, want 0 after one reservation", available)
	}
}

// TestStorageCannotOverbookReservations asserts a second booking cannot take a
// DG slot that is already tentatively reserved.
func TestStorageCannotOverbookReservations(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 4, 4)
	sl := e.seedStorage(t, 1)

	first := e.dgBookingToDocs(t, v, "OWNER-1", "CNTR-1")
	if _, err := e.booking.VerifyStorage(first.ID, sl.ID); err != nil {
		t.Fatalf("verify storage for first booking: %v", err)
	}

	second := e.dgBookingToDocs(t, v, "OWNER-2", "CNTR-2")
	_, err := e.booking.VerifyStorage(second.ID, sl.ID)
	if !errors.Is(err, domain.ErrNoCapacity) {
		t.Fatalf("second reservation err = %v, want ErrNoCapacity", err)
	}
	got, _ := e.booking.Get(second.ID)
	if got.State != domain.StateDocsSubmitted {
		t.Fatalf("second booking state = %s, want docs_submitted", got.State)
	}
	if got.StorageLocked {
		t.Fatal("second booking must not report locked storage")
	}
	used, available := usedAndAvailable(t, e, sl.ID)
	if used != 1 || available != 0 {
		t.Fatalf("used/available = %d/%d, want 1/0", used, available)
	}
}

// TestStorageCapacityHonouredUpToLimit asserts a location with two slots takes
// exactly two reservations.
func TestStorageCapacityHonouredUpToLimit(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 6, 6)
	sl := e.seedStorage(t, 2)

	for i, container := range []string{"CNTR-1", "CNTR-2"} {
		b := e.dgBookingToDocs(t, v, "OWNER", container)
		if _, err := e.booking.VerifyStorage(b.ID, sl.ID); err != nil {
			t.Fatalf("verify storage %d: %v", i+1, err)
		}
	}
	used, available := usedAndAvailable(t, e, sl.ID)
	if used != 2 || available != 0 {
		t.Fatalf("used/available = %d/%d, want 2/0", used, available)
	}

	third := e.dgBookingToDocs(t, v, "OWNER", "CNTR-3")
	if _, err := e.booking.VerifyStorage(third.ID, sl.ID); !errors.Is(err, domain.ErrNoCapacity) {
		t.Fatalf("third reservation err = %v, want ErrNoCapacity", err)
	}
}

// TestStorageSlotStaysOccupiedAfterDepositConfirms asserts promoting a
// reservation to a confirmed occupancy does not change the occupancy count.
func TestStorageSlotStaysOccupiedAfterDepositConfirms(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 4, 4)
	sl := e.seedStorage(t, 1)

	b := e.dgBookingToDocs(t, v, "OWNER-1", "CNTR-1")
	if _, err := e.booking.VerifyStorage(b.ID, sl.ID); err != nil {
		t.Fatalf("verify storage: %v", err)
	}
	if _, err := e.booking.AllocateSpace(b.ID); err != nil {
		t.Fatalf("allocate space: %v", err)
	}
	if _, _, err := e.booking.PayDeposit(b.ID, 5000, "DEP-1"); err != nil {
		t.Fatalf("pay deposit: %v", err)
	}

	used, available := usedAndAvailable(t, e, sl.ID)
	if used != 1 || available != 0 {
		t.Fatalf("used/available = %d/%d, want 1/0 after confirmation", used, available)
	}
	other := e.dgBookingToDocs(t, v, "OWNER-2", "CNTR-2")
	if _, err := e.booking.VerifyStorage(other.ID, sl.ID); !errors.Is(err, domain.ErrNoCapacity) {
		t.Fatalf("reservation on a confirmed-full location err = %v, want ErrNoCapacity", err)
	}
}

// TestStorageSlotFreedAfterCancellation asserts a released slot becomes usable
// again.
func TestStorageSlotFreedAfterCancellation(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 4, 4)
	sl := e.seedStorage(t, 1)

	b := e.dgBookingToDocs(t, v, "OWNER-1", "CNTR-1")
	if _, err := e.booking.VerifyStorage(b.ID, sl.ID); err != nil {
		t.Fatalf("verify storage: %v", err)
	}
	if _, err := e.booking.Cancel(b.ID, "owner cancelled"); err != nil {
		t.Fatalf("cancel: %v", err)
	}
	used, available := usedAndAvailable(t, e, sl.ID)
	if used != 0 || available != 1 {
		t.Fatalf("used/available = %d/%d, want 0/1 after cancellation", used, available)
	}

	next := e.dgBookingToDocs(t, v, "OWNER-2", "CNTR-2")
	if _, err := e.booking.VerifyStorage(next.ID, sl.ID); err != nil {
		t.Fatalf("reservation after release: %v", err)
	}
	used, available = usedAndAvailable(t, e, sl.ID)
	if used != 1 || available != 0 {
		t.Fatalf("used/available = %d/%d, want 1/0", used, available)
	}
}

// TestStorageLocationsAreIndependent asserts occupancy is tracked per location.
func TestStorageLocationsAreIndependent(t *testing.T) {
	e := newTestEnv(t)
	v := e.seedVoyage(t, 6, 6)
	slA := e.seedStorage(t, 1)
	slB, err := e.storage.Create(storage.CreateRequest{Zone: "DG-B", Capacity: 1})
	if err != nil {
		t.Fatalf("create storage B: %v", err)
	}

	first := e.dgBookingToDocs(t, v, "OWNER-1", "CNTR-1")
	if _, err := e.booking.VerifyStorage(first.ID, slA.ID); err != nil {
		t.Fatalf("verify storage A: %v", err)
	}
	second := e.dgBookingToDocs(t, v, "OWNER-2", "CNTR-2")
	if _, err := e.booking.VerifyStorage(second.ID, slB.ID); err != nil {
		t.Fatalf("verify storage B: %v", err)
	}

	usedA, availA := usedAndAvailable(t, e, slA.ID)
	usedB, availB := usedAndAvailable(t, e, slB.ID)
	if usedA != 1 || availA != 0 || usedB != 1 || availB != 0 {
		t.Fatalf("A used/avail = %d/%d, B used/avail = %d/%d, want 1/0 each", usedA, availA, usedB, availB)
	}
}
