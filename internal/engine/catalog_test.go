package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

func catalogLine(id, repository string, labels map[string]string) string {
	encoded, err := json.Marshal(labels)
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%s\t%s\t%s", id, repository, encoded)
}

func requiredLabels(key string) map[string]string {
	return map[string]string{
		pluginLabelKey:    key,
		pluginLabelName:   strings.ToUpper(key),
		pluginLabelKind:   "instrument",
		pluginLabelFormat: "clap",
		pluginLabelPath:   "/plugins/" + key + ".clap",
	}
}

func TestParseCatalog(t *testing.T) {
	first := requiredLabels("alpha")
	first[pluginLabelRuntime] = "wine"
	first[pluginLabelMemory] = "2g"
	first[pluginLabelCPUs] = "2"
	first[pluginLabelPids] = "512"
	first[pluginLabelStartup] = "12s"
	first[pluginLabelDeveloper] = "Example Audio"
	first[pluginLabelURL] = "https://example.com/alpha"
	first[pluginLabelDemo] = "true"
	first[pluginLabelResource] = "heavy"

	second := requiredLabels("beta")

	output := strings.Join([]string{
		catalogLine("id1", "localhost/alpha:dev", first),
		catalogLine("id1", "localhost/alpha-copy:dev", first),
		catalogLine("id2", "<none>:<none>", second),
		catalogLine("id3", "localhost/beta:dev", second),
	}, "\n")

	plugins, err := parseCatalog(output)
	if err != nil {
		t.Fatalf("parse catalog: %v", err)
	}
	if len(plugins) != 2 {
		t.Fatalf("got %d plugins, want 2", len(plugins))
	}
	if plugins[0].Key != "alpha" || plugins[1].Key != "beta" {
		t.Fatalf("plugins are not sorted by key: %q, %q", plugins[0].Key, plugins[1].Key)
	}

	alpha := plugins[0]
	if alpha.Image != "localhost/alpha:dev" || alpha.Runtime != "wine" || alpha.Memory != "2g" || alpha.CPUs != "2" || alpha.Pids != "512" {
		t.Fatalf("alpha labels were not parsed: %+v", alpha)
	}
	if alpha.Developer != "Example Audio" || alpha.URL != "https://example.com/alpha" ||
		!alpha.Demo || alpha.Resource != "heavy" {
		t.Fatalf("alpha metadata was not parsed: %+v", alpha)
	}
	if alpha.Startup != 12*time.Second {
		t.Fatalf("alpha startup = %v, want 12s", alpha.Startup)
	}
	if plugins[1].Startup != 30*time.Second {
		t.Fatalf("beta startup = %v, want default 30s", plugins[1].Startup)
	}
}

func TestParseCatalogRejectsDuplicateKey(t *testing.T) {
	output := strings.Join([]string{
		catalogLine("id1", "localhost/alpha:dev", requiredLabels("alpha")),
		catalogLine("id2", "localhost/alpha-copy:dev", requiredLabels("alpha")),
	}, "\n")

	_, err := parseCatalog(output)
	if err == nil || !strings.Contains(err.Error(), "duplicate plugin key") {
		t.Fatalf("parse catalog error = %v, want duplicate plugin key", err)
	}
}
