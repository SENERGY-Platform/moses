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

package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strconv"

	"github.com/SENERGY-Platform/go-service-base/struct-logger/attributes"
	"github.com/SENERGY-Platform/moses/lib/config"
	"github.com/SENERGY-Platform/moses/lib/domain"
	"github.com/SENERGY-Platform/moses/lib/jsguard"
	"github.com/SENERGY-Platform/moses/lib/platformhttp"
	"github.com/SENERGY-Platform/moses/lib/repo"
	moses_runtime "github.com/SENERGY-Platform/moses/lib/runtime"
	"github.com/SENERGY-Platform/moses/lib/util"
	sc_jwt "github.com/SENERGY-Platform/service-commons/pkg/jwt"
	"github.com/gin-gonic/gin"
)

func init() {
	environmentEndpoints = append(environmentEndpoints, EnvironmentEndpoints)
}

// EnvironmentEndpoints serves the environment model. GET returns exactly what
// PUT accepts, so an export can be edited and put back.
//
// Each route is its own function returning method, path and handler, because
// swaggo reads annotations above a function declaration only.
func EnvironmentEndpoints(config config.Config, environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions, router gin.IRouter) {
	for _, route := range []func(repo.Environments, repo.Shares, DeviceCatalog, GraphMirror, RuntimeNotifier, Permissions) (string, string, gin.HandlerFunc){
		listEnvironmentsH,
		getEnvironmentH,
		putEnvironmentH,
		postEnvironmentH,
		validateEnvironmentH,
		deleteEnvironmentH,
		patchEnvironmentStateH,
		getSwaggerDocH,
	} {
		method, path, handler := route(environments, shares, catalog, mirror, notifier, permissions)
		router.Handle(method, path, handler)
	}
}

// @Summary List environments
// @Description Every environment owned by the caller, ordered by name. Empty list, never null. An administrator asks for every environment with `all=true`; that list is not ordered, and anybody else asking for it gets 403.
// @Tags Environment
// @Produce json
// @Security Bearer
// @Param all query bool false "list every environment instead of only the caller's; requires the admin role"
// @Success 200 {array} domain.Environment
// @Failure 400 {string} string "the token is missing or unreadable, or all is not a boolean"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 403 {string} string "all=true without the admin role"
// @Failure 500 {string} string "error message"
// @Router /environments [get]
func listEnvironmentsH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodGet, "/environments", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		//everybody, an admin included, lists only their own unless all=true is
		//asked for: a tool that looks an environment up by name would otherwise
		//find a foreign one of the same name and start runs in it. mayAccess is
		//untouched, so an admin still opens any single environment.
		all, ok := listAllRequested(gc, token, "environment")
		if !ok {
			return
		}
		result, err := listFor(gc, environments, token, all)
		if err != nil {
			util.Logger.Error("unable to list environments", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to list environments")
			return
		}
		gc.JSON(http.StatusOK, result)
	}
}

// EnvironmentView is one environment as the api returns it: the definition PUT
// accepts plus a read-only quarantine, present only while the crash brake holds
// the environment back.
type EnvironmentView struct {
	domain.Environment
	Quarantine *repo.Quarantine `json:"quarantine,omitempty"`
}

// @Summary Export one environment
// @Description Returns the definition PUT accepts, plus a read-only `quarantine` present only while the crash brake is holding the environment back after a script crash; edit and save the environment to clear it.
// @Tags Environment
// @Produce json
// @Security Bearer
// @Param id path string true "environment id"
// @Success 200 {object} api.EnvironmentView
// @Failure 401 {string} string "the token carries no subject"
// @Failure 404 {string} string "no such environment, or no access to it"
// @Failure 500 {string} string "error message"
// @Router /environments/{id} [get]
func getEnvironmentH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodGet, "/environments/:id", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		env, err := environments.Get(gc.Request.Context(), gc.Param("id"))
		if errors.Is(err, repo.ErrNotFound) {
			gc.String(http.StatusNotFound, "not found")
			return
		}
		if err != nil {
			util.Logger.Error("unable to read environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to read environment")
			return
		}
		if !mayAccess(token, env) {
			// 404 not 403: existence is not information for a caller
			// without access
			gc.String(http.StatusNotFound, "not found")
			return
		}
		gc.JSON(http.StatusOK, EnvironmentView{Environment: env, Quarantine: quarantineOf(notifier, env.Id)})
	}
}

// @Summary Create or replace one environment
// @Description Idempotent. The id in the path wins over the one in the body, so a document can be copied to a new id without editing it. Ownership comes from the token on create and never transfers on update; owner is served read-only and a value in the body is ignored. An asset without an external_ref gets a platform device created for it, and a device created that way is deleted again when the asset that carried it is gone from the document; a device attached to an asset by the caller is never deleted. Renaming an asset also renames the device that was created for it, again never a device the caller attached. external_managed says which is which and is decided by the server, so sending it has no effect. Who the devices of this environment are shared with is not part of the document: it is kept beside it and changed through /environments/{id}/shares, so an export carries no shares and an import hands nothing to the accounts of the environment it came from. A put to an id nothing is stored under starts unshared, even where an earlier environment under that id was shared. The environment is also mirrored as a graph in the device-repository, rebuilt from the document on every save, so a change made to that graph by hand does not survive; external_graph_ref names the graph and is decided by the server, so sending it has no effect either. A graph that was deleted, for instance by an account the environment is shared with as graph admin, is created anew, given the stored share set and its ref stored; only the answer of permissions-v2 that it stores no rights for the graph counts as deleted, any other refusal keeps the ref. A meter graph an earlier version of moses wrote for this environment is deleted on save. An asset's submetered_by hangs it, in that mirrored graph, under the device of the named asset instead of its zone, as long as that asset is in the same top level zone; a reference to a missing asset, one outside that zone, or one that closes a cycle is refused with 400. An asset's feeds_into adds a second edge in the same graph, to the device of the named asset, whose reading also contains what the asset feeds in; a reference to a missing asset, one outside that zone, the asset itself or the asset submetered_by names is refused with 400, and an edge that would close a loop is left out of the graph. An asset's meter_parents names one or more weighted parents, each an asset or one of the meter_groups, and is stored and exported but not mirrored; an unknown or repeated parent, one outside the asset's top level zone, a meter group spanning top level zones, weights that are not either all omitted or all set and summing to 100, more than 100 parents and a cycle are refused with 400. Before anything is written, every device type, service and attached device the document names is read from the platform, and one it cannot serve is a problem in the same 400: a device type that does not exist or has no service of this service's protocol, a channel's service the device type does not have or that belongs to another protocol, a sensor's service whose declared time path cannot take a reading from moses, and an attached device that does not exist, that the caller may not write, since moses publishes into it, or that is of another device type. A device the stored document already carried with the same device type is not read again.
// @Description
// @Description Send back the `version` of the document you read and the write is refused with 409 if anybody stored a change in between; the response of every successful write carries the new version. Sending 0, or leaving the field out, writes unchecked — which is what a client that knows nothing of the field does, and what makes losing a concurrent edit, and the devices only the other document still references, possible.
// @Tags Environment
// @Accept json
// @Produce json
// @Security Bearer
// @Param id path string true "environment id"
// @Param environment body domain.Environment true "the environment"
// @Success 200 {object} domain.Environment
// @Failure 400 {object} domain.ValidationError "every problem, with the path of the offending field"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 404 {string} string "the environment belongs to somebody else"
// @Failure 409 {string} string "the document was changed since it was read; the message names both versions"
// @Failure 413 {string} string "the request body is larger than the allowed limit"
// @Failure 500 {string} string "error message"
// @Failure 502 {string} string "the platform could not be read to check the document; nothing was changed"
// @Router /environments/{id} [put]
func putEnvironmentH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodPut, "/environments/:id", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		env := domain.Environment{}
		if !bindEnvironment(gc, &env) {
			return
		}
		// path wins over body, so a document can be copied to a new id
		env.Id = gc.Param("id")
		// read out before anything else touches the document: this is the one
		// field of the body that is about the write rather than about the content
		carried := env.Version

		// previous stays nil for a document that is new under this id, including a
		// copy put under a fresh one: nothing of it was provisioned by moses, so
		// none of its devices may be deleted with it later
		var previous *domain.Environment

		existing, err := environments.Get(gc.Request.Context(), env.Id)
		switch {
		case err == nil:
			if !mayAccess(token, existing) {
				gc.String(http.StatusNotFound, "not found")
				return
			}
			// ownership never transfers through an import
			env.Owner = existing.Owner
			previous = &existing
			// The conflict is decided HERE, before anything outside the store is
			// touched. Everything below has an effect that outlives a refused
			// request: provisioning creates platform devices, mirrorGraph rewrites
			// a graph, and the cleanup after the write deletes devices - and it is
			// that last one the version exists for, because a loser deleting a
			// device the winner still publishes through is the damage.
			//
			// This check is NOT the guard. Two callers can pass it in the same
			// instant; the compare-and-swap in the store is what decides. What it
			// is, is the difference between the ordinary conflict - a second
			// editor working from a stale document - having no side effects at
			// all, and having the side effects of a write that never happened.
			if carried > 0 && carried != existing.Version {
				writeVersionConflict(gc, env.Id, carried, existing.Version)
				return
			}
		case errors.Is(err, repo.ErrNotFound):
			env.Owner = token.GetUserId()
			// a version carried against a document that is not stored is not a
			// conflict: putting an export under a new id is how a document is
			// copied, and that export carries the version of the original
			carried = 0
		default:
			util.Logger.Error("unable to read environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to read environment")
			return
		}

		if !checkEnvironment(gc, catalog, token, previous, &env) {
			return
		}
		// validated, and the first write follows: from here on a caller that goes
		// away must not stop the steps half-way
		ctx, cancel := mutationContext(gc)
		defer cancel()
		if previous == nil {
			// an id that is new here starts unshared. After validation, so a refused
			// put leaves the set alone, and before provisioning rather than after the
			// write, which would delete the set of a share that arrived in between
			clearShares(ctx, shares, env.Id)
		}

		//which devices moses may delete is decided from the stored document, not
		//from the flags the client sent back
		reconcileManagedFlags(previous, &env)
		//and so is which graph it owns: a copy under a new id must not write into
		//the graph of the document it was copied from
		reconcileGraphRef(previous, &env)

		//after validation, before the write: a refused document creates nothing
		created, err := provisionDevices(ctx, catalog, token, &env)
		if err != nil {
			gc.String(http.StatusInternalServerError, "%s", err.Error())
			return
		}

		//after provisioning, so the graph carries the devices this save created,
		//and before the write, so the ref it assigns is stored with the document.
		//Best effort: see mirrorGraph
		graphBefore := env.ExternalGraphRef
		mirrorGraph(ctx, mirror, permissions, token, &env)
		//before the write as well, so a delete that worked is stored as an
		//empty ref and one that failed keeps it for the next save
		dropMeterGraph(mirror, token, &env)

		stored, err := storeEnvironment(ctx, environments, env, carried)
		conflict := &repo.VersionConflictError{}
		switch {
		case err == nil:
		case errors.As(err, &conflict):
			// the narrow case the check above cannot catch: the winning write
			// landed between the read and this one. The devices this call may
			// have created are left standing and logged, which is the same thing
			// a failed write has always left behind - and the cleanup below,
			// the one that deletes, is what does not run
			util.Logger.Warn("a concurrent write won, this one was refused",
				"environment", env.Id, "carried_version", conflict.Expected, "stored_version", conflict.Stored)
			gc.String(http.StatusConflict, "%s", conflict.Error())
			return
		default:
			util.Logger.Error("unable to store environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to store environment")
			return
		}
		// the store counts the version, so the answer carries what it decided and
		// not what the request brought
		env.Version = stored
		// after the write: the runtime reads the definition back, so notifying
		// earlier would restart it on the old one
		notifyReload(notifier, env.Id)
		// also after the write, and for the same reason in reverse: a failed write
		// must leave every device standing, or the stored document would point at
		// devices that no longer exist
		deleteDevices(ctx, catalog, token, env.Id, orphanedDevices(previous, &env))
		// next to the deletion and for the same reason: a refused or a failed
		// write must not touch a device, and neither must the loser of a 409.
		// previous is nil on a create by put, and then there is no earlier name;
		// created is passed so a device this save just made is not read back
		renameDevices(ctx, catalog, token, env.Id, renamedDevices(previous, &env, created))
		if previous != nil {
			//after the write: a device that got the share set of a document that
			//was never stored would be shared for nothing. Best effort, see
			//inheritShares
			inheritShares(ctx, shares, permissions, token, &env,
				newlySharedResources(created, graphBefore, env.ExternalGraphRef))
		}
		gc.JSON(http.StatusOK, env)
	}
}

// storeEnvironment writes with the concurrency check the caller asked for.
// carried is the version the client sent back, and zero is what a client that
// does not know the field sends - those writes go through unchecked, and are
// still given a version of their own by the store.
func storeEnvironment(ctx context.Context, environments repo.Environments, env domain.Environment, carried int64) (int64, error) {
	if carried > 0 {
		return environments.PutIfVersion(ctx, env, carried)
	}
	return environments.Put(ctx, env)
}

// mutationTimeout bounds a mutation that no longer ends with its request, and with
// it every device-repository write of that mutation; only its reads are held to the
// shorter read timeout. It is well above the api's write timeout of two minutes,
// so a slow platform still gets to finish, while a call that hangs cannot hold the handler forever.
const mutationTimeout = platformhttp.WriteTimeout

// mutationContext keeps the values of the request and drops its cancellation, so
// a client or gateway that closes the connection cannot stop a handler between
// two platform steps that only make sense together.
func mutationContext(gc *gin.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(gc.Request.Context()), mutationTimeout)
}

// writeVersionConflict answers a refused write with both versions in the
// message: the only useful reaction is to read the document again, and a caller
// that cannot see how far behind it was cannot tell a stale editor from a bug.
func writeVersionConflict(gc *gin.Context, id string, carried int64, stored int64) {
	conflict := &repo.VersionConflictError{Id: id, Expected: carried, Stored: stored}
	util.Logger.Info("refused a write against an outdated version",
		"environment", id, "carried_version", carried, "stored_version", stored)
	gc.String(http.StatusConflict, "%s", conflict.Error())
}

// @Summary Create an environment with a server assigned id
// @Description Any id in the body is ignored. Nested entities may omit their ids and get one assigned. An asset without an external_ref gets a platform device created for it, which is then deleted again when the asset or the environment is gone; a device attached to an asset by the caller is never deleted. external_managed is decided by the server and is always false on create. owner is the caller's user id, decided by the server and ignored in the body. A created environment is shared with nobody; its devices are shared through /environments/{id}/shares afterwards. The environment is also mirrored as a graph in the device-repository; external_graph_ref names that graph and is assigned by the server, so sending it has no effect. A version in the body is ignored as well: a document that is being created has nothing to be concurrent with, and the one in the response is the one to send back on the next PUT. An asset's submetered_by hangs it, in that mirrored graph, under the device of the named asset instead of its zone, as long as that asset is in the same top level zone; a reference to a missing asset, one outside that zone, or one that closes a cycle is refused with 400. An asset's feeds_into adds a second edge in the same graph, to the device of the named asset, whose reading also contains what the asset feeds in; a reference to a missing asset, one outside that zone, the asset itself or the asset submetered_by names is refused with 400, and an edge that would close a loop is left out of the graph. An asset's meter_parents names one or more weighted parents, each an asset or one of the meter_groups, and is stored and exported but not mirrored; an unknown or repeated parent, one outside the asset's top level zone, a meter group spanning top level zones, weights that are not either all omitted or all set and summing to 100, more than 100 parents and a cycle are refused with 400. Before anything is written, every device type, service and attached device the document names is read from the platform, and one it cannot serve is a problem in the same 400: a device type that does not exist or has no service of this service's protocol, a channel's service the device type does not have or that belongs to another protocol, a sensor's service whose declared time path cannot take a reading from moses, and an attached device that does not exist, that the caller may not write, since moses publishes into it, or that is of another device type.
// @Tags Environment
// @Accept json
// @Produce json
// @Security Bearer
// @Param environment body domain.Environment true "the environment"
// @Success 201 {object} domain.Environment
// @Failure 400 {object} domain.ValidationError "every problem, with the path of the offending field"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 413 {string} string "the request body is larger than the allowed limit"
// @Failure 500 {string} string "error message"
// @Failure 502 {string} string "the platform could not be read to check the document; nothing was changed"
// @Router /environments [post]
func postEnvironmentH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodPost, "/environments", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		env, ok := readNewEnvironment(gc, catalog, token)
		if !ok {
			return
		}

		//nothing here was provisioned by moses yet, so an external_managed the
		//client sent along claims a right over a device it does not have, and an
		//external_graph_ref a right over somebody's graph
		reconcileManagedFlags(nil, &env)
		reconcileGraphRef(nil, &env)
		//validated, so from here on the create runs to its end even when the
		//caller goes away: stopping it would leave devices no document names
		ctx, cancel := mutationContext(gc)
		defer cancel()
		//before anything is created: an id used before this one may have left a
		//set behind, and dropping it after the write would drop the set of a
		//share that arrived in between
		clearShares(ctx, shares, env.Id)

		//after validation, before the write: a refused document creates nothing
		if _, err := provisionDevices(ctx, catalog, token, &env); err != nil {
			gc.String(http.StatusInternalServerError, "%s", err.Error())
			return
		}

		mirrorGraph(ctx, mirror, permissions, token, &env)

		//unchecked on purpose: the id is fresh, so there is no stored version to
		//compare against, and the store starts a new document at 1
		stored, err := environments.Put(ctx, env)
		if err != nil {
			util.Logger.Error("unable to store environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to store environment")
			return
		}
		env.Version = stored
		notifyReload(notifier, env.Id)
		gc.JSON(http.StatusCreated, env)
	}
}

// EnvironmentValidation is the answer to a document that passes validation.
type EnvironmentValidation struct {
	Valid bool `json:"valid"`
}

// @Summary Check an environment without storing it
// @Description Takes the body of POST /environments and runs exactly the validation POST runs, so a document is refused here with the answer POST would refuse it with: 400 with every problem and the path of its field, 413 for an oversized body. That includes reading, and only reading, every device type, service and attached device the document names from the platform, and a platform that cannot be read answers 502, never 200. Nothing is created or changed: no document is stored, no platform device and no graph is created, no share set is touched and no running simulation is reloaded.
// @Description
// @Description A 200 says the document passes validation, not that a create will succeed: the device-repository can still refuse to create a device, or a device type can change in between.
// @Tags Environment
// @Accept json
// @Produce json
// @Security Bearer
// @Param environment body domain.Environment true "the environment"
// @Success 200 {object} EnvironmentValidation "the document passes validation"
// @Failure 400 {object} domain.ValidationError "every problem, with the path of the offending field"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 413 {string} string "the request body is larger than the allowed limit"
// @Failure 502 {string} string "the platform could not be read to check the document"
// @Router /environments/validate [post]
func validateEnvironmentH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	// gin prefers this static segment over :id and falls back to :id for longer
	// paths, so an environment stored under the id "validate" keeps its routes
	return http.MethodPost, "/environments/validate", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		if _, ok := readNewEnvironment(gc, catalog, token); !ok {
			return
		}
		gc.JSON(http.StatusOK, EnvironmentValidation{Valid: true})
	}
}

// @Summary Delete one environment and its runtime state
// @Description The platform devices moses created for the assets of this environment are deleted with it. Devices attached to an asset by the caller stay, together with their timeseries. The graph this environment is mirrored as is deleted with it, together with a meter graph an earlier version of moses wrote for it, and so is the record of who its devices were shared with. Neither a device nor a graph that cannot be deleted fails the request.
// @Tags Environment
// @Security Bearer
// @Param id path string true "environment id"
// @Success 204 {string} string "deleted, or there was nothing to delete"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 404 {string} string "the environment belongs to somebody else"
// @Failure 500 {string} string "error message"
// @Router /environments/{id} [delete]
func deleteEnvironmentH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodDelete, "/environments/:id", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		env, err := environments.Get(gc.Request.Context(), gc.Param("id"))
		if errors.Is(err, repo.ErrNotFound) {
			// deleting something that is not there is not an error
			gc.Status(http.StatusNoContent)
			return
		}
		if err != nil {
			util.Logger.Error("unable to read environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to read environment")
			return
		}
		if !mayAccess(token, env) {
			gc.String(http.StatusNotFound, "not found")
			return
		}
		//once the document is gone its devices have to follow, so a caller
		//that goes away must not stop the delete in between
		ctx, cancel := mutationContext(gc)
		defer cancel()
		err = environments.Delete(ctx, env.Id)
		if err != nil {
			util.Logger.Error("unable to delete environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to delete environment")
			return
		}
		notifyRemove(notifier, env.Id)
		//after the delete: a failed delete leaves the environment, and it has to
		//keep the devices it publishes through. Devices the user picked stay in
		//either case, they are inventory of the platform and not ours to remove
		deleteDevices(ctx, catalog, token, env.Id, managedDevicesOf(&env))
		//also after the delete, and best effort for the same reason: a graph
		//without an environment is cheaper than a delete that fails
		deleteGraph(mirror, token, &env)
		//and the share set with it, so an id used again is not shared with the
		//accounts of the environment that is gone. The store drops it too; this
		//covers a deployment whose store does not
		clearShares(ctx, shares, env.Id)
		gc.Status(http.StatusNoContent)
	}
}

// patchEnvironmentStateH turns a boundary condition from outside the simulation.
// The room climate case is what it exists for: set a hall temperature and the
// sensors in that hall pick it up on their next tick, which is what the legacy
// world/room state was reaching for and never finished.
//
// @Summary Set live state of one running environment
// @Description Merges the given values into the live state. Only the keys named are touched; everything else keeps running. Context is the shared surroundings every zone reads, zones and assets are keyed by their id from the definition. Takes effect on the next tick of the scripts that read it, and is not a change to the definition.
// @Description
// @Description A context key the environment's `timeline` governs is a declared function of time and cannot be moved from here: a value differing from the declared one is refused with 400. Sending the value GET on this path handed out is not a move and is accepted, so reading the state, editing one key and sending the whole thing back works unchanged.
// @Tags Environment
// @Accept json
// @Produce json
// @Security Bearer
// @Param id path string true "environment id"
// @Param state body repo.StateChange true "the values to set"
// @Success 204 {string} string "applied"
// @Failure 400 {string} string "the body is unreadable, empty, holds a value that is not plain data or nests deeper than 32 levels or holds more than 10000 elements, names a zone or asset the definition does not have, or moves a context key the timeline governs; a change wrong in both ways names both"
// @Failure 401 {string} string "the token carries no subject"
// @Failure 404 {string} string "no such environment, no access to it, or it is not running here"
// @Failure 409 {string} string "a history run of this environment is in progress, so it stands at a past instant"
// @Failure 500 {string} string "error message"
// @Failure 413 {string} string "the request body is larger than the allowed limit"
// @Router /environments/{id}/state [patch]
func patchEnvironmentStateH(environments repo.Environments, shares repo.Shares, catalog DeviceCatalog, mirror GraphMirror, notifier RuntimeNotifier, permissions Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodPatch, "/environments/:id/state", func(gc *gin.Context) {
		token, ok := requireUser(gc)
		if !ok {
			return
		}
		id := gc.Param("id")

		existing, err := environments.Get(gc.Request.Context(), id)
		switch {
		case errors.Is(err, repo.ErrNotFound):
			gc.String(http.StatusNotFound, "not found")
			return
		case err != nil:
			util.Logger.Error("unable to read environment", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "unable to read environment")
			return
		}
		if !mayAccess(token, existing) {
			gc.String(http.StatusNotFound, "not found")
			return
		}

		change := repo.StateChange{}
		if !bindLimitedJSON(gc, &change, maxDocumentBytes, "unable to read the request body as a state change: ") {
			return
		}
		if change.Empty() {
			gc.String(http.StatusBadRequest, "the state change is empty, so it would do nothing")
			return
		}

		if err := checkChangeValues(change); err != nil {
			gc.String(http.StatusBadRequest, "%s", err.Error())
			return
		}
		err = setState(notifier, id, change)
		unknownIds := &repo.UnknownIdsError{}
		governed := &repo.TimelineGovernedError{}
		switch {
		case err == nil:
			gc.Status(http.StatusNoContent)
		//both kinds of refusal are a 400, and the message is taken off the error
		//itself rather than off the matched type: a change that names an unknown
		//id AND a governed key is reported as one error carrying both, and
		//printing only the half that matched first would send its author back for
		//a second round trip
		case errors.As(err, &unknownIds), errors.As(err, &governed):
			gc.String(http.StatusBadRequest, "%s", err.Error())
		case errors.Is(err, moses_runtime.ErrHistoryRunning):
			//409 and not 404: the environment is here and known, it just stands at
			//a past instant, and the change would be thrown away with the state the
			//run replaces
			gc.String(http.StatusConflict, "%s", err.Error())
		case errors.Is(err, repo.ErrNotRunning), errors.Is(err, ErrNoRuntime):
			//404 and not 409: from outside, an environment this instance does not
			//run is indistinguishable from one that does not exist here
			gc.String(http.StatusNotFound, "the environment is not running here")
		default:
			util.Logger.Error("unable to set the environment state", attributes.ErrorKey, err, "environment", id)
			gc.String(http.StatusInternalServerError, "unable to set the environment state")
		}
	}
}

// @Summary The generated openapi specification of this service
// @Tags Doc
// @Produce json
// @Success 200 {string} string "the specification"
// @Failure 500 {string} string "error message"
// @Router /doc [get]
func getSwaggerDocH(_ repo.Environments, _ repo.Shares, _ DeviceCatalog, _ GraphMirror, _ RuntimeNotifier, _ Permissions) (string, string, gin.HandlerFunc) {
	return http.MethodGet, "/doc", func(gc *gin.Context) {
		// committed, and regenerated at image build time by go generate
		if _, err := os.Stat(swaggerDocPath); err != nil {
			util.Logger.Warn("the openapi specification is not present", attributes.ErrorKey, err)
			gc.String(http.StatusInternalServerError, "the specification was not generated for this build")
			return
		}
		gc.Header("Content-Type", gin.MIMEJSON)
		gc.File(swaggerDocPath)
	}
}

const swaggerDocPath = "docs/swagger.json"

// requireUser reads the caller's token. Every handler goes through here, which
// makes it the trust boundary.
//
// TRUST BOUNDARY, BY DESIGN: the token is parsed, not verified - the api gateway
// checks signature and claims first, as it does for the sibling services, so a
// garbage signature or expired token passes here. environment_test.go pins that
// so it is not read as an oversight. Expose moses without a validating gateway
// and this function is the one place to change.
//
// The check that is ours: a payload without a subject parses fine and yields an
// empty user id, which would be stored as owner and match every other
// subjectless token. That is a 401; an unparseable token is a 400.
//
// The returned token carries the raw credential, because downstream calls
// forward it. Never serialise it into a response or a log line.
func requireUser(gc *gin.Context) (sc_jwt.Token, bool) {
	token, err := sc_jwt.GetParsedToken(gc.Request)
	if err != nil {
		gc.String(http.StatusBadRequest, "%s", err.Error())
		return token, false
	}
	if token.GetUserId() == "" {
		gc.String(http.StatusUnauthorized, "the token carries no subject")
		return token, false
	}
	return token, true
}

// listAllRequested reads the all query parameter of a list route; resource names
// what is listed, so the refusal fits the route it came from. ok is false when
// the answer was already written: the value is not a boolean, or a caller
// without the admin role asked for every document.
func listAllRequested(gc *gin.Context, token sc_jwt.Token, resource string) (all bool, ok bool) {
	raw, present := gc.GetQuery("all")
	if !present {
		return false, true
	}
	all, err := strconv.ParseBool(raw)
	if err != nil {
		gc.String(http.StatusBadRequest, "all has to be a boolean, got %q", raw)
		return false, false
	}
	if all && !token.IsAdmin() {
		//403 and not the 404 the single document routes answer with: this is
		//about a right the caller does not have, not about whether one document
		//exists
		gc.String(http.StatusForbidden, "only an administrator may list every %s", resource)
		return false, false
	}
	return all, true
}

// listFor serves the whole store only for an admin who asked for it. The role is
// checked again here, and not only in listAllRequested, so that a caller which
// skips that check lists too little rather than everybody's environments.
func listFor(gc *gin.Context, environments repo.Environments, token sc_jwt.Token, all bool) ([]domain.Environment, error) {
	if all && token.IsAdmin() {
		return environments.All(gc.Request.Context())
	}
	return environments.ListByOwner(gc.Request.Context(), token.GetUserId())
}

// mayAccess is the single place that decides access; owner based for now,
// permissions-v2 sharing replaces the body without touching a handler.
func mayAccess(token sc_jwt.Token, env domain.Environment) bool {
	return env.Owner == token.GetUserId() || token.IsAdmin()
}

// accessibleEnvironment reads one environment and answers the access question in
// one step, writing the response itself when the answer is no. ok is false when
// the handler must return without doing anything else.
//
// Missing and forbidden are both 404, as everywhere else here: existence is not
// information for a caller without access.
func accessibleEnvironment(gc *gin.Context, environments repo.Environments, token sc_jwt.Token, id string) (domain.Environment, bool) {
	env, err := environments.Get(gc.Request.Context(), id)
	switch {
	case errors.Is(err, repo.ErrNotFound):
		gc.String(http.StatusNotFound, "not found")
		return env, false
	case err != nil:
		util.Logger.Error("unable to read environment", attributes.ErrorKey, err)
		gc.String(http.StatusInternalServerError, "unable to read environment")
		return env, false
	}
	if !mayAccess(token, env) {
		gc.String(http.StatusNotFound, "not found")
		return env, false
	}
	return env, true
}

// bindEnvironment reads a whole environment from the body, with the limit and
// the message every route taking one shares.
func bindEnvironment(gc *gin.Context, env *domain.Environment) bool {
	return bindLimitedJSON(gc, env, maxDocumentBytes, "unable to read the request body as an environment: ")
}

// checkEnvironment is the one validation POST, PUT and validate run: it assigns
// missing ids, validates, checks what the document names on the platform and
// answers 400 with both kinds of problem, or 502 when the platform cannot be
// read. It changes nothing but env; previous is the stored document on a PUT.
func checkEnvironment(gc *gin.Context, catalog DeviceCatalog, token sc_jwt.Token, previous *domain.Environment, env *domain.Environment) bool {
	domain.AssignIds(env)
	problems := []domain.Problem{}
	if err := domain.Validate(*env); err != nil {
		var invalid *domain.ValidationError
		if !errors.As(err, &invalid) {
			writeValidationError(gc, err)
			return false
		}
		problems = append(problems, invalid.Problems...)
	}
	platform, err := checkPlatform(gc, catalog, token, previous, env)
	if err != nil {
		//a failed check is neither a pass nor the document's fault, so it is no 400
		//either, even next to problems of its own: a 400 carries every problem
		log := util.Logger.Error
		if gc.Request.Context().Err() != nil {
			log = util.Logger.Warn
		}
		log("unable to check the document against the platform", attributes.ErrorKey, err, "environment", env.Id)
		gc.String(http.StatusBadGateway, "unable to read the device types and devices this document names from the platform, so it was neither checked nor stored; try again later")
		return false
	}
	problems = append(problems, platform...)
	if len(problems) == 0 {
		return true
	}
	sort.SliceStable(problems, func(a, b int) bool { return problems[a].Path < problems[b].Path })
	writeValidationError(gc, &domain.ValidationError{Problems: problems})
	return false
}

// readNewEnvironment reads and validates the body of a create, with the fields
// the server decides already set. ok is false when the answer was written.
func readNewEnvironment(gc *gin.Context, catalog DeviceCatalog, token sc_jwt.Token) (env domain.Environment, ok bool) {
	if !bindEnvironment(gc, &env) {
		return env, false
	}
	//before validation: the id in the body is replaced by a fresh one and must
	//not be checked for uniqueness against the rest of the document
	env.Id = ""
	env.Owner = token.GetUserId()
	//a create has nothing to be concurrent with: the id is assigned here and
	//nobody else knows it yet, so a version in the body is as meaningless as
	//the id in it
	env.Version = 0
	return env, checkEnvironment(gc, catalog, token, nil, &env)
}

// writeValidationError returns every problem with its path, so a caller can
// mark the offending fields.
func writeValidationError(gc *gin.Context, err error) {
	var invalid *domain.ValidationError
	if !errors.As(err, &invalid) {
		gc.String(http.StatusBadRequest, "%s", err.Error())
		return
	}
	gc.JSON(http.StatusBadRequest, invalid)
}

// checkChangeValues holds a state change to the bounds a script's state.set
// meets, so no stored value can grow past what the runtime copies.
func checkChangeValues(change repo.StateChange) error {
	check := func(scope string, values map[string]interface{}) error {
		for key, value := range values {
			if err := jsguard.CheckPlainData(value); err != nil {
				return fmt.Errorf("%s %q: %w", scope, key, err)
			}
		}
		return nil
	}
	if err := check("context", change.Context); err != nil {
		return err
	}
	for id, values := range change.Zones {
		if err := check("zone "+id, values); err != nil {
			return err
		}
	}
	for id, values := range change.Assets {
		if err := check("asset "+id, values); err != nil {
			return err
		}
	}
	return nil
}
