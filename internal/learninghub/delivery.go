package learninghub

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// DeliveryRecord tracks one delivered notification keyed by (report_id, peer, delivery_type).
type DeliveryRecord struct {
	ReportID     string    `json:"report_id"`
	Peer         int64     `json:"peer"`
	DeliveryType string    `json:"delivery_type"`
	DeliveredAt  time.Time `json:"delivered_at"`
}

// DeliveryJournal prevents duplicate Telegram delivery of reports and quizzes across restarts.
type DeliveryJournal struct {
	filePath string
	mu       sync.Mutex
	records  map[string]DeliveryRecord
}

func NewDeliveryJournal(filePath string) *DeliveryJournal {
	j := &DeliveryJournal{
		filePath: filePath,
		records:  make(map[string]DeliveryRecord),
	}
	j.load()
	return j
}

func deliveryKey(reportID string, peer int64, deliveryType string) string {
	return reportID + ":" + deliveryType + ":" + string(rune(0)) + fmtInt64(peer)
}

func fmtInt64(v int64) string {
	b, _ := json.Marshal(v)
	return string(b)
}

func (j *DeliveryJournal) load() {
	if j.filePath == "" {
		return
	}
	data, err := os.ReadFile(j.filePath)
	if err != nil {
		return
	}
	var recs map[string]DeliveryRecord
	if err := json.Unmarshal(data, &recs); err == nil && recs != nil {
		j.records = recs
	}
}

func (j *DeliveryJournal) saveLocked() {
	if j.filePath == "" {
		return
	}
	_ = os.MkdirAll(filepath.Dir(j.filePath), 0700)
	data, err := json.MarshalIndent(j.records, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(j.filePath, data, 0600)
}

// HasDelivered checks if (reportID, peer, deliveryType) has already been sent.
func (j *DeliveryJournal) HasDelivered(reportID string, peer int64, deliveryType string) bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	_, ok := j.records[deliveryKey(reportID, peer, deliveryType)]
	return ok
}

// MarkDelivered records delivery atomically and persists to disk.
func (j *DeliveryJournal) MarkDelivered(reportID string, peer int64, deliveryType string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.records[deliveryKey(reportID, peer, deliveryType)] = DeliveryRecord{
		ReportID:     reportID,
		Peer:         peer,
		DeliveryType: deliveryType,
		DeliveredAt:  time.Now().UTC(),
	}
	j.saveLocked()
}
