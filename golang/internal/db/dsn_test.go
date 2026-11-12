package db

import (
	"testing"
	"time"

	mysql "github.com/go-sql-driver/mysql"
)

func TestNormalizeDSNPinsUTCAndParseTime(t *testing.T) {
	got, err := normalizeDSN("user:secret@tcp(db.internal:3306)/upseek?charset=utf8mb4")
	if err != nil {
		t.Fatalf("normalizeDSN: %v", err)
	}
	parsed, err := mysql.ParseDSN(got)
	if err != nil {
		t.Fatalf("ParseDSN: %v", err)
	}
	if !parsed.ParseTime {
		t.Fatal("ParseTime was not forced true")
	}
	if parsed.Loc != time.UTC {
		t.Fatalf("Loc = %v, want UTC", parsed.Loc)
	}
	if parsed.Params["time_zone"] != "'+00:00'" {
		t.Fatalf("time_zone = %q, want '+00:00'", parsed.Params["time_zone"])
	}
}
