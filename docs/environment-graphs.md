# Environment graphs

## Scope

**Applies when** an environment is stored or deleted over the environment api,
in a deployment that has a reachable device-repository. **Delimitation:** the
neighbouring case is the graph a user drew by hand in the graph view — the same
resource, the same api, opposite rule: that one is a document its author owns
and nothing overwrites it. A graph carrying the attribute `moses/environment` is
not that; it is a projection and is replaced wholesale on every save. The
runtime path is out of scope as well: `PATCH /environments/{id}/state` changes
live values, not the definition, and touches no graph.

## What is mirrored

Every environment is mirrored as one graph in the device-repository, so that
applications which consume the platform's graphs — the graph view, the energy
flow evaluations — see a simulated site the way they see a real one. The mapping
lives in `lib/graphs`, as a pure function, and is:

| Environment | Graph |
|---|---|
| the environment | the graph; attribute `moses/environment` = environment id |
| its name | the `name` attribute of the root node |
| a zone, at any depth | a node with the zone id, `name` attribute = zone name |
| a zone's parent | an edge from the zone's node to the parent's node |
| a top level zone | an edge to the node `root` |
| an asset with an `external_ref` | a node with `resource_type: device`, id and `resource_id` = the device id, `name` attribute = asset name |
| an asset with an `external_thing_ref` | a node with `resource_type: thing`, id and `resource_id` = the thing id, `name` attribute = asset name, **instead of** the device node - see "A measuring point instead of a device" |
| an asset with `outside_graph: true` | no node and no edge, like an asset without a device - see "An asset kept outside the graph" |
| an asset's zone, or the device of the asset named by `submetered_by` | an edge from the device node to that node - see `docs/submetering.md` for the five cases that fall back to the zone |

## The four conventions that are contract

None of these is expressed in a schema, all of them are what the frontend
assumes, and `lib/graphs/build_test.go` pins each one:

- **An edge points from the child to the parent.** `from_node_id` is the
  contained thing, `to_node_id` the container. Reversing it reverses the tree
  for every reader.
- **The root node has the id `root`.** Readers find it by that id, not by
  looking for the node without outgoing edges.
- **The display name of a graph is the `name` attribute of its root node.** A
  graph has no name field of its own.
- **A device node carries the device id in both `id` and `resource_id`.** The
  frontend addresses the node by id, the repository resolves the device by
  resource id.

## Why an asset without a device is missing

An asset with no `external_ref` publishes nowhere - a helper inside the
simulation, a computed total, a placeholder for something not yet provisioned -
and there is nothing behind it a consumer of the graph could read. Assets
without a device are therefore left out; the zone they sit in is still there,
so nothing disappears from the structure.

## An asset kept outside the graph

An asset with `outside_graph: true` keeps its device attached and publishing,
but the mirror writes no node for it and no edge leaves it. The field is
optional, set by the author of the document, needs the asset's `external_ref`
and excludes `external_thing_ref`: a thing asks for a node, this asks for none.
Both combinations are refused with `400` at the asset's `outside_graph`, and so
are two assets on one device that disagree on the flag: the mirror writes one
node per device, so a carrier without the flag would bring the node back.

An asset naming it in `submetered_by` or `feeds_into` finds no node to attach
to and falls back to its zone, as for a target without a device - see
`docs/submetering.md`.

## A measuring point instead of a device

An asset may name a measuring point - a "thing" of the device-repository - in
`external_thing_ref`. The field is optional, set by the author of the document
and never by the server, and needs the asset's `external_ref`: the device is
what publishes. The mirror then writes **a node with `resource_type: thing`**,
whose id and `resource_id` are the thing id, **in place of the device's node**.
The device stays attached to the asset and keeps publishing; it is only not in
the graph.

This is what a meter swap needs. A thing carries the devices that measured it
one after the other (`device_links` with a half-open `[from, until)` each), and a
reader that follows a counter across the swap finds the swap in the structure:
a thing node whose links meet. The device-repository refuses a graph that holds a
thing together with a device that is, or ever was, linked to it, so the device
cannot stay as a second node next to it.

- **Edges attach at the node the asset has.** `submetered_by` and `feeds_into`
  naming an asset with a measuring point hang at the thing, not at the device that
  has no node any more.
- **One node per measuring point.** Two assets naming the same thing - the old
  and the new meter of a swap - give one node, in the zone of the first asset in
  document order, like two assets on one device.
- **A device is either in the graph or behind a thing, not both.** Two assets
  carrying one device have to name the same measuring point, or none; a
  document where they disagree is refused with 400 at the second asset's
  `external_thing_ref`.
- **The thing has to exist.** It is read with the other platform references
  before anything is written (every distinct id once, 50 to a query), and an
  unknown one is a 400 at its asset. Without that the device-repository would
  refuse the whole graph with `references unknown thing`, and since mirroring is
  best effort the graph would stay out of date behind a warning.
- **The thing is never the end node.** The repository refuses a thing as the one
  node without outgoing edges; that is the root here, which is never an asset.
- **Its id may not be one the document already uses.** A measuring point takes
  the node of its device, so it shares the id space of the graph with every
  device ref and every zone and asset id. A collision does not fail the mirror,
  it misdirects it: the node of the id's first owner stands, and the
  `submetered_by` and `feeds_into` of the loser attach to it - edges nobody
  wrote, at an asset that named no such target. Both are a 400 at the
  `external_thing_ref`. Real ids do not collide, the repository mints
  `urn:infai:ses:thing:` against `urn:infai:ses:device:`, which is why this is a
  refusal rather than something the mirror works around.
- **A measuring point is read again on every save.** A device the stored
  document already carried with the same device type is not read a second time;
  a thing is, because a thing is deleted on its own and a deleted one would
  otherwise surface only when the repository refuses the whole graph. The price
  is that a measuring point somebody deleted refuses **every** save of that
  environment, an unrelated one included, until the field is taken out.

**Boundary.** The feature is per asset: without `external_thing_ref` the mirror is
what it was. Setting it on an asset whose graph already carries history on the
device node is a change of that graph: the correction to now removes the device
node, and a version of an edge that is not valid at now and still points at it is
refused with 400 (`device-repository/docs/graph-validity.md`). A graph without
history - a freshly built one - is not affected. The links of a thing are made
through the device-repository after the document is written, since the thing's
creation drops `device_links` and a link is checked against the graphs that
name the thing; moses neither creates things nor links them.

## Why every edge has the weight 100

Weights apportion a flow: one meter supplying two areas is 70/30. A location
topology has no such split — every node has one parent and passes on
everything it has. The unweighted case is spelled `100`, not `0`, because the
repository validates the graph before storing it and rejects any edge weight
outside `1..100`, as well as any node whose outgoing weights sum to something
other than 0 or 100. "No edge carries anything" is not a graph it accepts;
"every edge carries all of it" is the same statement in a form it does.

Sub-metering (`docs/submetering.md`) does not change this: it moves *where* an
asset's edge attaches - to a device instead of a zone - not what share of the
flow it carries. The one exception is `feeds_into`: a device with it has a
second parent and both edges carry 50, so the outgoing weights still sum to 100.

## The mirror is not a document

The graph is rebuilt from the environment on every save and written in full. A
node moved, renamed or removed by hand in a graph editor does not survive the
next save - two editable representations of one site would otherwise drift,
with no rule to decide which one is right. That includes the edits of a graph writer
(`docs/sharing.md`); the rights on the graph survive the rewrite.

## Who owns which graph

`external_graph_ref` on the environment names the mirror. The server assigns and
enforces it; a value sent by a client is discarded, for the same reason
`external_managed` is (`docs/device-lifecycle-of-assets.md`): the whole document
is sent on every update, so an echoed or invented ref would let one environment
write into the graph of another.

- **An update of a stored document keeps the stored ref.**
- **A create, and a put to an id that is new here, start without one** and get a
  fresh graph. This is the case a copy of an export falls into: its ref still
  points at the graph of the original, and honouring it would have the copy
  overwrite that graph on save and delete it on delete. **A copy owns no graph.**

The ref cannot be generated in moses. A put to a graph id the repository does
not know is a permission check against a resource that has no permissions yet
and is answered with `403`; only a create without an id yields a usable id. That
is why the mirror is written *before* the environment document — the ref comes
back from the create and is stored in the same write, instead of needing a
second one. `lib/test/graph_test.go` pins this against the real service, because
nothing in the client's signatures says it.

## A deleted graph is created again

A graph admin (`docs/sharing.md`) may delete the graph. The next save then
creates a new graph, stores its ref with the document and gives it the stored
share set. The repository answers a write to a deleted graph with `403`, which
is also what a refused caller gets, so moses creates a new graph only when
permissions-v2 then answers its rights read with `404` and the message
`not found`: the device-repository removes the rights of a graph on delete. Any
other answer, or none, is a `WARN` and keeps the ref.

## A meter graph left by an earlier version

An earlier version also mirrored each environment as a meter graph, named by
`external_meter_graph_ref`. The ref is still stored, but never taken from a
request body nor served. The next `PUT` deletes that graph before the document
write and stores the document without the ref; a `404` counts as deleted. A
failed delete is a `WARN` with the environment and the graph id, keeps the ref so
the next save tries again, and does not fail the request. Deleting the
environment deletes the meter graph along with the location graph; a share does
not reach it.

## Failures do not fail the request

Mirroring and deleting the graph are best effort. A failure is a `WARN` with the
environment and the graph, and the request succeeds — the same trade the device
cleanup makes, and for the same reason: an orphaned or stale graph is cheaper
than a save that fails, and it is recoverable by hand. A reader being
unreachable is not something the caller of a save can act on.

The graph delete runs after the document delete, so a failed delete leaves the
environment and it keeps its graph. The graph write runs before the document
write, so a failed write leaves a graph ahead of what is stored. For an
environment that already has a ref, the next successful save corrects that graph.
For one that does not — a create whose write failed — the ref was never stored,
so the retry creates a second graph and the first is orphaned.

## Known gaps

- **A graph whose rights never reached permissions-v2 is taken for deleted.**
  The device-repository writes the initial rights after the graph and retries
  a failed write in the background; a save in between creates a second graph
  and orphans the first.
- **A create whose document write fails orphans the graph it just created.**
  The ref only exists in that request, so the retry mints another one. Bounded
  by how often the store fails, and the alternative — writing the document
  first and the ref in a second write — leaks the same way when that second
  write fails, at the price of an extra write on every create.
- **The mirror inherits the concurrency gap of the document.** `PUT` is a
  read-modify-write without a version, so of two concurrent updates the loser's
  graph can be the one that stays.
