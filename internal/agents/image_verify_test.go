package agents

import (
	"context"
	"testing"
)

var testImageCredentials = credentialSnapshot{
	{Name: "deepseek-official/DEEPSEEK_API_KEY", Value: "sk-test-credential-value-123456"},
	{Name: "filecred/WB_AGENT_PROVIDER_CREDENTIAL", Value: "file-credential-value-abcdef"},
}

func TestImageVerifyPassesARecipeBuiltImageAndWritesAReceipt(t *testing.T) {
	t.Parallel()
	engine := newFakeEngine()
	engine.add(newGoodImage(goodID("a"), "arm64"))
	service, _ := newTestService(t, engine, testImageCredentials)
	result, err := service.Verify(context.Background(), goodID("a"))
	if err != nil || result.Status != ImageStatusCurrent {
		t.Fatalf("verify = %+v, %v", result, err)
	}
	if engine.liveContainers() != 0 {
		t.Fatal("a probe container remains")
	}
}
