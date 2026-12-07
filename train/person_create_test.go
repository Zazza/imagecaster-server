package train

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func (e *env) createPerson(body string) *httptest.ResponseRecorder {
	e.t.Helper()
	return e.do(http.MethodPost, "/api/train/people", strings.NewReader(body), "application/json")
}

func createdPerson(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var resp struct {
		Person map[string]any `json:"person"`
	}
	require.NoError(t, json.Unmarshal(rec.Body.Bytes(), &resp), rec.Body.String())
	return resp.Person
}

func TestCreatePerson(t *testing.T) {
	t.Run("ok, empty base is Z-Image", func(t *testing.T) {
		e := newEnv(t)
		rec := e.createPerson(`{"name":"Anna","gender":"woman"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		p := createdPerson(t, rec)
		assert.Equal(t, "anna", p["name"])
		assert.Equal(t, "anna_woman", p["trigger"])
		assert.Equal(t, "woman", p["gender"])
		assert.Equal(t, baseZImage, p["base"])
		assert.Equal(t, "", p["lora"])
		assert.Equal(t, false, p["identity"])
		assert.Equal(t, false, p["previous"])
		assert.NotContains(t, rec.Body.String(), "embedding")

		card := e.card("anna")
		assert.Equal(t, "", card["lora"])
		assert.Nil(t, card["identity"])
		assert.NoFileExists(t, e.loraPath("anna"))
		listed, ok := e.peopleRaw()["anna"]
		require.True(t, ok, "person without a LoRA must be listed")
		assert.Equal(t, "", listed["lora"])
	})
	t.Run("ok with base and display name", func(t *testing.T) {
		e := newEnv(t)
		rec := e.createPerson(`{"name":"anna","gender":"woman","base":"Moss-Image","display_name":"  Аня   Петрова "}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		p := createdPerson(t, rec)
		assert.Equal(t, baseMoss, p["base"])
		assert.Equal(t, "Аня Петрова", p["display_name"])
	})
	for _, tc := range []struct{ name, body string }{
		{"bad name", `{"name":"a","gender":"woman"}`},
		{"name with path", `{"name":"../anna","gender":"woman"}`},
		{"bad gender", `{"name":"anna","gender":"child"}`},
		{"bad base", `{"name":"anna","gender":"woman","base":"SD1.5"}`},
		{"not json", `name=anna`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t)
			rec := e.createPerson(tc.body)
			require.Equal(t, http.StatusBadRequest, rec.Code, rec.Body.String())
			assert.Equal(t, "invalid_request", errorCode(t, rec))
			matches, err := filepath.Glob(filepath.Join(e.cfg.LoraDir, "*.person.json"))
			require.NoError(t, err)
			assert.Empty(t, matches)
		})
	}
	t.Run("name taken by a card", func(t *testing.T) {
		e := newEnv(t)
		writePersonCard(t, e.cfg.LoraDir, "anna", "woman", baseZImage)
		rec := e.createPerson(`{"name":"ANNA","gender":"woman"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "name_taken", errorCode(t, rec))
	})
	t.Run("name taken by a LoRA file", func(t *testing.T) {
		e := newEnv(t)
		require.NoError(t, os.WriteFile(e.loraPath("anna"), []byte("lora-anna"), 0o644))
		rec := e.createPerson(`{"name":"anna","gender":"woman"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "name_taken", errorCode(t, rec))
	})
	t.Run("name taken by a running job", func(t *testing.T) {
		e := newEnv(t)
		e.submit("anna", "woman")
		e.waitStarted()
		rec := e.createPerson(`{"name":"anna","gender":"woman"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "busy", errorCode(t, rec))
	})
	t.Run("display name taken on the same base", func(t *testing.T) {
		e := newEnv(t)
		writePersonDisplay(t, e.cfg.LoraDir, "anna", baseZImage, "Аня")
		rec := e.createPerson(`{"name":"maria","gender":"woman","display_name":"аня"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "display_taken", errorCode(t, rec))
		assert.Contains(t, rec.Body.String(), `display name \"аня\" is already used`)
		assert.NotContains(t, rec.Body.String(), `name \"maria\" is already used`)
	})
	t.Run("conflicts name the normalized tech name", func(t *testing.T) {
		e := newEnv(t)
		writePerson(t, e.cfg.LoraDir, "anna", "woman", baseZImage, 2000)
		rec := e.createPerson(`{"name":"ANNA","gender":"woman"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "name_taken", errorCode(t, rec))
		assert.Contains(t, rec.Body.String(), `name \"anna\" is already used`)
		assert.NotContains(t, rec.Body.String(), "ANNA")
	})
	t.Run("display name kept in its stored spelling", func(t *testing.T) {
		e := newEnv(t)
		writePersonDisplay(t, e.cfg.LoraDir, "anna", baseSDXL, "Аня")
		rec := e.createPerson(`{"name":"maria","gender":"woman","display_name":"аня"}`)
		require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
		assert.Equal(t, "Аня", createdPerson(t, rec)["display_name"])
	})
	t.Run("display name that is a tech name", func(t *testing.T) {
		e := newEnv(t)
		writePerson(t, e.cfg.LoraDir, "anna", "woman", baseZImage, 2000)
		rec := e.createPerson(`{"name":"maria","gender":"woman","display_name":"anna"}`)
		require.Equal(t, http.StatusConflict, rec.Code, rec.Body.String())
		assert.Equal(t, "display_taken", errorCode(t, rec))
	})
}

func TestPeople_ListsCardWithoutLoraFile(t *testing.T) {
	e := newEnv(t)
	writePerson(t, e.cfg.LoraDir, "anna", "woman", baseZImage, 2000)
	require.NoError(t, os.Remove(e.loraPath("anna")))
	writePersonCard(t, e.cfg.LoraDir, "bella", "woman", baseMoss)

	people := e.peopleRaw()
	require.Len(t, people, 2)
	assert.Equal(t, "", people["anna"]["lora"], "a card whose LoRA file is gone is listed without a LoRA")
	assert.Equal(t, "", people["bella"]["lora"])
	assert.Equal(t, baseMoss, people["bella"]["base"])
}

func TestRename_CardOnlyPerson(t *testing.T) {
	e := newEnv(t)
	writePersonCard(t, e.cfg.LoraDir, "anna", "woman", baseZImage)
	require.Equal(t, http.StatusOK, e.setDisplay("anna", "Аня", false).Code)

	rec := e.rename("anna", `{"name":"maria"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "", createdPerson(t, rec)["lora"])
	assert.NoFileExists(t, filepath.Join(e.cfg.LoraDir, "anna.person.json"))
	card := e.card("maria")
	assert.Equal(t, "maria", card["name"])
	assert.Equal(t, "", card["lora"])
	assert.Equal(t, "Аня", card["display_name"])
	matches, err := filepath.Glob(filepath.Join(e.cfg.LoraDir, "*.safetensors"))
	require.NoError(t, err)
	assert.Empty(t, matches)

	same := e.rename("maria", `{"name":"maria"}`)
	require.Equal(t, http.StatusOK, same.Code, same.Body.String())
	assert.Equal(t, "", createdPerson(t, same)["lora"])
}

func TestIdentityEndpoint_CardOnlyPerson(t *testing.T) {
	e := newEnv(t)
	e.m.SetIdentityBuilder(&fakeIdentity{available: true})
	require.Equal(t, http.StatusOK, e.createPerson(`{"name":"anna","gender":"woman"}`).Code)

	rec := e.postIdentity("anna", 3)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.NotContains(t, rec.Body.String(), "embedding")
	p := createdPerson(t, rec)
	assert.Equal(t, true, p["identity"])
	assert.Equal(t, "", p["lora"])

	listed := e.peopleRaw()["anna"]
	require.NotNil(t, listed)
	assert.Equal(t, true, listed["identity"])
	assert.Equal(t, "", listed["lora"])
	emb, err := ReadIdentity(e.cfg.LoraDir, "anna")
	require.NoError(t, err)
	assert.Len(t, emb, 512)
}

func TestRename_CardPointingToForeignLoraKeepsFile(t *testing.T) {
	e := newEnv(t)
	writePerson(t, e.cfg.LoraDir, "boris", "man", baseZImage, 2000)
	p := Person{Name: "anna", Trigger: "anna_woman", Gender: "woman", Base: baseZImage, Lora: "boris"}
	data, err := json.Marshal(p)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(e.cfg.LoraDir, "anna.person.json"), data, 0o644))

	rec := e.rename("anna", `{"name":"maria"}`)
	require.Equal(t, http.StatusOK, rec.Code, rec.Body.String())
	assert.Equal(t, "lora-boris", e.loraContent("boris"))
	assert.NoFileExists(t, e.loraPath("maria"))
	assert.Equal(t, "boris", e.card("boris")["lora"])
	assert.Equal(t, "", e.card("maria")["lora"])
}

func TestRetrain_CardWriteFailureLeavesNoOrphan(t *testing.T) {
	t.Run("person without a LoRA", func(t *testing.T) {
		e := newEnv(t)
		writePersonCard(t, e.cfg.LoraDir, "anna", "woman", baseZImage)
		rec := e.post(modeFields("anna", "woman", "retrain"), photos(t, 10))
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		j := decodeJob(t, rec)
		e.waitStarted()
		card := filepath.Join(e.cfg.LoraDir, "anna.person.json")
		require.NoError(t, os.Remove(card))
		require.NoError(t, os.MkdirAll(card, 0o755))

		e.finishRun(runResult{writeOutput: true})
		got := e.waitStatus(j.ID(), "failed")
		e.m.Wait()

		require.NotNil(t, got.Error)
		assert.Equal(t, "install_failed", got.Error.Code)
		assert.Empty(t, e.safetensorsInLoraDir())
	})
	t.Run("unreadable card with a LoRA does not touch the LoRA", func(t *testing.T) {
		e := newEnv(t)
		writePerson(t, e.cfg.LoraDir, "anna", "woman", baseZImage, 2000)
		rec := e.post(modeFields("anna", "woman", "retrain"), photos(t, 10))
		require.Equal(t, http.StatusAccepted, rec.Code, rec.Body.String())
		j := decodeJob(t, rec)
		e.waitStarted()
		card := filepath.Join(e.cfg.LoraDir, "anna.person.json")
		require.NoError(t, os.Remove(card))
		require.NoError(t, os.MkdirAll(card, 0o755))

		e.finishRun(runResult{writeOutput: true})
		got := e.waitStatus(j.ID(), "failed")
		e.m.Wait()

		require.NotNil(t, got.Error)
		assert.Equal(t, "install_failed", got.Error.Code)
		assert.Equal(t, "lora-anna", e.loraContent("anna"))
		matches, err := filepath.Glob(filepath.Join(e.m.prevDir(), "*"))
		require.NoError(t, err)
		assert.Empty(t, matches, "no staged copy may stay behind")
	})
}
