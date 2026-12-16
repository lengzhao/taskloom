package sql

import "testing"

func TestCommandSchemaBeforeExplicitWaits(t *testing.T) {
	const checksum = "a75707096aad30c2d35f66d454adf8e5c20d7284b72315998432b473765ed5f6"
	for _, m := range migrations {
		if m.id == "command/001" {
			if migrationChecksum(m) != checksum {
				t.Fatal("command/001 schema changed; extend event_rows in a new migration")
			}
			return
		}
	}
	t.Fatal("missing command/001")
}
