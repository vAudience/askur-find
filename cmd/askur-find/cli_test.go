// SPDX-License-Identifier: AGPL-3.0-only

package main

import (
	"bytes"
	"context"
	"encoding/json"
	askurfind "github.com/vAudience/askur-find"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPopFolder(t *testing.T) {
	folder, rest, ok := popFolder([]string{"myfolder", "--query", "x"})
	require.True(t, ok)
	assert.Equal(t, "myfolder", folder)
	assert.Equal(t, []string{"--query", "x"}, rest)

	_, _, ok = popFolder([]string{"--query", "x"})
	assert.False(t, ok, "leading flag → no folder")

	_, _, ok = popFolder(nil)
	assert.False(t, ok)
}

func TestSplitCSV(t *testing.T) {
	assert.Equal(t, []string{"a", "b", "c"}, splitCSV(" a, b ,c "))
	assert.Nil(t, splitCSV(""))
	assert.Nil(t, splitCSV("  "))
}

func TestFilterFlagsToFilter(t *testing.T) {
	f := &filterFlags{scope: "project", memoryType: "decision", status: "active", entities: "a,b", includeExpired: true}
	flt, err := f.toFilter()
	require.NoError(t, err)
	assert.Equal(t, []askurfind.Scope{askurfind.ScopeProject}, flt.Scopes)
	assert.Equal(t, []askurfind.MemoryType{askurfind.MemoryTypeDecision}, flt.MemoryTypes)
	assert.Equal(t, []askurfind.MemoStatus{askurfind.MemoStatusActive}, flt.Statuses)
	assert.Equal(t, []string{"a", "b"}, flt.EntitiesAny)
	assert.True(t, flt.IncludeExpired)
}

func TestEmit_JSONEnvelopeShape(t *testing.T) {
	var buf bytes.Buffer
	emit(&buf, cmdRetrieve, []resultDTO{{ChunkID: "chk_1", MemoID: "mem_1", Score: 0.5}}, true, func() string { return "" })

	var env cliEnvelope
	require.NoError(t, json.Unmarshal(buf.Bytes(), &env))
	assert.Nil(t, env.Error)
	assert.Equal(t, cmdRetrieve, env.Meta.Command)
	assert.NotEmpty(t, env.Meta.Version)
	// data round-trips as the DTO slice
	raw, _ := json.Marshal(env.Data)
	assert.Contains(t, string(raw), "chk_1")
}

func TestHelpIsNotAnError(t *testing.T) {
	for _, arg := range []string{"help", "-h", "--help"} {
		assert.Equal(t, exitOK, runCLI(context.Background(), []string{arg}), arg)
	}
}

func TestTrustTierFlags_RefuseWhatIsNoTier(t *testing.T) {
	for _, v := range []string{"hostil", "unknown,hostil", "Hostile", ",", " "} {
		_, err := (&filterFlags{excludeTrustTier: v}).toFilter()
		assert.ErrorContains(t, err, flagExcludeTrustTier, "%q", v)
		_, err = (&filterFlags{trustTier: v}).toFilter()
		assert.ErrorContains(t, err, flagTrustTier, "%q", v)
	}
	f, err := (&filterFlags{excludeTrustTier: "unknown, hostile"}).toFilter()
	require.NoError(t, err)
	assert.Equal(t, []askurfind.TrustTier{askurfind.TrustTierUnknown, askurfind.TrustTierHostile}, f.Event.ExcludeTrustTiers)
}
