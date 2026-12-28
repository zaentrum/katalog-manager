package storageops

import (
	"context"
	"log"
	"time"

	"github.com/zaentrum/katalog-manager/internal/storage"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// Watch asks every storage for its mark and its free space at once and then
// every so often (storage.Every), until ctx ends, and keeps what it said in the
// catalog. A storage another instance made or changed is read before. With one
// storage it asks none.
func (s *Service) Watch(ctx context.Context) {
	every := time.NewTicker(storage.Every)
	defer every.Stop()
	was := map[string]string{}
	for {
		s.look(ctx, was)
		select {
		case <-ctx.Done():
			return
		case <-every.C:
		}
	}
}

// look is one round of Watch; was is each storage's state as last logged.
func (s *Service) look(ctx context.Context, was map[string]string) {
	s.changing.Lock()
	err := s.Load(ctx)
	s.changing.Unlock()
	if err != nil && ctx.Err() == nil && was[""] != err.Error() {
		log.Printf("storages: %v", err)
	}
	if was[""] = ""; err != nil {
		was[""] = err.Error()
	}
	s.set.AskAll(ctx)
	if ctx.Err() != nil {
		return
	}
	for _, d := range s.set.All() {
		is := d.State()
		if before, known := was[d.ID]; before != is.Word && (known || is.Word != storage.Connected) {
			log.Printf("storages: %s is %s %s", d.Name, is.Word, is.Why)
		}
		was[d.ID] = is.Word
		if err := s.st.KeepStorageState(ctx, store.StorageRow{ID: d.ID, State: is.Word, Since: is.Since, Size: is.Size, Free: is.Free}); err != nil {
			log.Printf("storages: how %s is could not be kept: %v", d.Name, err)
		}
	}
}
