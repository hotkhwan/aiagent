package apijob

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"
)

// Billing says what a job was charged to.
const (
	BilledKey   = "key"   // the API key's credit; counts against the caps
	BilledLogin = "login" // the login subscription; never counts
)

const (
	ledgerKeepEntries = 200
	ledgerKeepDays    = 120
)

// Entry is one job as the ledger remembers it.
type Entry struct {
	ID      string    `json:"id"`
	Dir     string    `json:"dir"`    // the job folder under the workspace
	Status  string    `json:"status"` // running | done | error | timeout | abandoned
	CostUSD float64   `json:"costUsd"`
	Billed  string    `json:"billed"`
	Model   string    `json:"model"`
	Err     string    `json:"error,omitempty"`
	Start   time.Time `json:"start"`
	End     time.Time `json:"end,omitempty"`
}

type slot struct {
	PID    int       `json:"pid"`
	Start  time.Time `json:"start"`
	Budget float64   `json:"budget"`
	Billed string    `json:"billed"`
}

type ledgerFile struct {
	Days    map[string]float64 `json:"days"` // YYYY-MM-DD -> USD charged to the key
	Entries []Entry            `json:"entries"`
	Running map[string]slot    `json:"running"`
}

func dayKey(t time.Time) string { return t.Format("2006-01-02") }

// withLedger runs fn on the ledger under an exclusive flock, so the service
// and `aiagent research` processes share one count, and writes it back.
func (s *Store) withLedger(fn func(*ledgerFile) error) error {
	lock, err := os.OpenFile(filepath.Join(s.Dir, "ledger.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX); err != nil {
		return err
	}
	defer syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
	path := filepath.Join(s.Dir, "ledger.json")
	l := ledgerFile{}
	if b, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(b, &l)
	}
	if l.Days == nil {
		l.Days = map[string]float64{}
	}
	if l.Running == nil {
		l.Running = map[string]slot{}
	}
	ferr := fn(&l)
	l.prune()
	b, _ := json.Marshal(l)
	if err := writeAtomic(path, b, 0o600); err != nil && ferr == nil {
		return err
	}
	return ferr
}

func (l *ledgerFile) prune() {
	if len(l.Entries) > ledgerKeepEntries {
		l.Entries = l.Entries[len(l.Entries)-ledgerKeepEntries:]
	}
	days := make([]string, 0, len(l.Days))
	for d := range l.Days {
		days = append(days, d)
	}
	sort.Strings(days)
	for len(days) > ledgerKeepDays {
		delete(l.Days, days[0])
		days = days[1:]
	}
}

// reap drops running slots whose process is gone or that are far past the
// longest timeout, charging a key-billed job its whole budget.
func (l *ledgerFile) reap(now time.Time) {
	for id, sl := range l.Running {
		if pidAlive(sl.PID) && now.Sub(sl.Start) < MaxTimeout+5*time.Minute {
			continue
		}
		delete(l.Running, id)
		if sl.Billed == BilledKey {
			l.Days[dayKey(sl.Start)] += sl.Budget
		}
		for i := range l.Entries {
			if l.Entries[i].ID == id && l.Entries[i].Status == "running" {
				l.Entries[i].Status, l.Entries[i].End = "abandoned", now
				if sl.Billed == BilledKey {
					l.Entries[i].CostUSD = sl.Budget
				}
			}
		}
	}
}

func (l *ledgerFile) spent(prefix string) float64 {
	var sum float64
	for d, v := range l.Days {
		if strings.HasPrefix(d, prefix) {
			sum += v
		}
	}
	return sum
}

// Summary is what the web shows. It carries no key.
type Summary struct {
	KeySet     bool    `json:"keySet"`
	Last4      string  `json:"last4"`
	Config     Config  `json:"config"`
	SpentToday float64 `json:"spentToday"`
	SpentMonth float64 `json:"spentMonth"`
	Running    int     `json:"running"`
	HardMaxJob float64 `json:"hardMaxJobUsd"`
	HardMaxDay float64 `json:"hardMaxDailyUsd"`
}

// Summary reads the key status, settings and the ledger's totals.
func (s *Store) Summary(now time.Time) Summary {
	set, last4 := s.KeyStatus()
	out := Summary{KeySet: set, Last4: last4, Config: s.Config(), HardMaxJob: HardMaxJobUSD, HardMaxDay: HardMaxDailyUSD}
	_ = s.withLedger(func(l *ledgerFile) error {
		l.reap(now)
		out.SpentToday = l.spent(dayKey(now))
		out.SpentMonth = l.spent(now.Format("2006-01"))
		out.Running = len(l.Running)
		return nil
	})
	return out
}

// Job looks one job up by id.
func (s *Store) Job(id string) (Entry, bool) {
	var e Entry
	found := false
	_ = s.withLedger(func(l *ledgerFile) error {
		l.reap(time.Now())
		for _, x := range l.Entries {
			if x.ID == id {
				e, found = x, true
			}
		}
		return nil
	})
	return e, found
}
