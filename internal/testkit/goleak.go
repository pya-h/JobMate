package testkit

import (
	"testing"

	"go.uber.org/goleak"
)

func VerifyNoLeaks(m *testing.M) {
	goleak.VerifyTestMain(m)
}
