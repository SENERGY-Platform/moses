/*
 * Copyright 2026 InfAI (CC SES)
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *    http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 */

package domain

import (
	"encoding/json"
	"strings"
	"testing"
)

func withMeasuringPoint() Environment {
	env := validEnvironment()
	env.Zones[0].Assets[0].ExternalThingRef = "urn:infai:ses:thing:abc"
	return env
}

func TestValidateAcceptsAMeasuringPointOnAnAssetWithADevice(t *testing.T) {
	if err := Validate(withMeasuringPoint()); err != nil {
		t.Fatal(err)
	}
}

// The device publishes, the measuring point only takes its node in the graph.
func TestValidateRejectsAMeasuringPointWithoutADevice(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Assets[0].ExternalRef = ""
	assertHasPath(t, Validate(env), "zones[0].assets[0].external_thing_ref")
}

func TestValidateBoundsTheLengthOfAMeasuringPointId(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Assets[0].ExternalThingRef = strings.Repeat("a", MaxExternalIdLength+1)
	assertHasPath(t, Validate(env), "zones[0].assets[0].external_thing_ref")
}

// A meter swap: two devices, one after the other, behind one measuring point.
func TestValidateAcceptsTwoAssetsWithDifferentDevicesOnOneMeasuringPoint(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Assets = append(env.Zones[0].Assets, Asset{
		Id: "asset-meter-old", Name: "Hauptzähler Strom alt", Kind: AssetMeter,
		ExternalRef: "urn:infai:ses:device:old", ExternalTypeId: "urn:infai:ses:device-type:abc",
		ExternalThingRef: "urn:infai:ses:thing:abc",
	})
	if err := Validate(env); err != nil {
		t.Fatal(err)
	}
}

// The mirror has one node per device. A second carrier naming no measuring
// point would leave the device in the graph next to the thing, which the
// device-repository refuses once the two are linked.
func TestValidateRejectsTwoAssetsOnOneDeviceThatDisagreeOnTheMeasuringPoint(t *testing.T) {
	second := func(thing string) Asset {
		return Asset{
			Id: "asset-meter-2", Name: "Hauptzähler Strom 2", Kind: AssetMeter,
			ExternalRef: "urn:infai:ses:device:abc", ExternalTypeId: "urn:infai:ses:device-type:abc",
			ExternalThingRef: thing,
		}
	}
	for name, thing := range map[string]string{"none": "", "another": "urn:infai:ses:thing:other"} {
		env := withMeasuringPoint()
		env.Zones[0].Assets = append(env.Zones[0].Assets, second(thing))
		assertHasPath(t, Validate(env), "zones[0].assets[1].external_thing_ref")
		if t.Failed() {
			t.Fatalf("%s: no problem at the later asset", name)
		}
	}
	// the other way round: the first carrier has none, the second one names it
	env := validEnvironment()
	env.Zones[0].Assets = append(env.Zones[0].Assets, second("urn:infai:ses:thing:abc"))
	assertHasPath(t, Validate(env), "zones[0].assets[1].external_thing_ref")

	agreeing := withMeasuringPoint()
	agreeing.Zones[0].Assets = append(agreeing.Zones[0].Assets, second("urn:infai:ses:thing:abc"))
	if err := Validate(agreeing); err != nil {
		t.Errorf("two carriers naming the same measuring point agree: %v", err)
	}
}

// A document without the field is stored and exported as before.
func TestAnAssetWithoutAMeasuringPointKeepsItOutOfItsJson(t *testing.T) {
	raw, err := json.Marshal(validEnvironment().Zones[0].Assets[0])
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "external_thing_ref") {
		t.Errorf("expected the field to be omitted, got %s", raw)
	}
	raw, _ = json.Marshal(withMeasuringPoint().Zones[0].Assets[0])
	if !strings.Contains(string(raw), `"external_thing_ref":"urn:infai:ses:thing:abc"`) {
		t.Errorf("expected the field in the json, got %s", raw)
	}
}

// A measuring point takes the node of its device, so its id shares the id space
// of the graph with the device refs. On a collision the node of the id's first
// owner stands and the loser's edges attach to it, which is an edge nobody
// wrote rather than a missing one.
func TestValidateRejectsAMeasuringPointThatIsTheDeviceOfAnotherAsset(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Assets = append(env.Zones[0].Assets, Asset{
		Id: "asset-meter-old", Name: "Hauptzähler Strom alt", Kind: AssetMeter,
		ExternalRef: "urn:infai:ses:thing:abc", ExternalTypeId: "urn:infai:ses:device-type:abc",
	})
	assertHasPath(t, Validate(env), "zones[0].assets[0].external_thing_ref")
}

// The same for the ids the document claims for itself: a zone whose id is the
// measuring point swallows its node, since both are keyed the same way.
func TestValidateRejectsAMeasuringPointThatRepeatsAnIdOfTheDocument(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Id = "urn:infai:ses:thing:abc"
	assertHasPath(t, Validate(env), "zones[0].assets[0].external_thing_ref")
}

func TestValidateAcceptsAnAssetOutsideTheGraphWithADevice(t *testing.T) {
	env := validEnvironment()
	env.Zones[0].Assets[0].OutsideGraph = true
	if err := Validate(env); err != nil {
		t.Fatal(err)
	}
}

// Without a device there is nothing to keep out of the graph: the flag would
// do nothing.
func TestValidateRejectsOutsideGraphWithoutADevice(t *testing.T) {
	env := validEnvironment()
	env.Zones[0].Assets[0].ExternalRef = ""
	env.Zones[0].Assets[0].OutsideGraph = true
	assertHasPath(t, Validate(env), "zones[0].assets[0].outside_graph")
}

// A measuring point asks for a node of the thing, the flag for no node.
func TestValidateRejectsOutsideGraphTogetherWithAMeasuringPoint(t *testing.T) {
	env := withMeasuringPoint()
	env.Zones[0].Assets[0].OutsideGraph = true
	assertHasPath(t, Validate(env), "zones[0].assets[0].outside_graph")
}

// The mirror has one node per device: a second carrier without the flag would
// write the node the first one keeps out, in either order.
func TestValidateRejectsTwoAssetsOnOneDeviceThatDisagreeOnOutsideGraph(t *testing.T) {
	second := func(outside bool) Asset {
		return Asset{
			Id: "asset-meter-2", Name: "Hauptzähler Strom 2", Kind: AssetMeter,
			ExternalRef: "urn:infai:ses:device:abc", ExternalTypeId: "urn:infai:ses:device-type:abc",
			OutsideGraph: outside,
		}
	}
	first := validEnvironment()
	first.Zones[0].Assets[0].OutsideGraph = true
	first.Zones[0].Assets = append(first.Zones[0].Assets, second(false))
	assertHasPath(t, Validate(first), "zones[0].assets[1].outside_graph")

	reverse := validEnvironment()
	reverse.Zones[0].Assets = append(reverse.Zones[0].Assets, second(true))
	assertHasPath(t, Validate(reverse), "zones[0].assets[1].outside_graph")

	agreeing := validEnvironment()
	agreeing.Zones[0].Assets[0].OutsideGraph = true
	agreeing.Zones[0].Assets = append(agreeing.Zones[0].Assets, second(true))
	if err := Validate(agreeing); err != nil {
		t.Errorf("two carriers both outside the graph agree: %v", err)
	}
}
