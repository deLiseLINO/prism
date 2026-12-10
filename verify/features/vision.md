# Vision input and sidecar

Image-capable models receive image input directly. When an image request routes to a text-only target, an enabled image-capable sidecar can describe the image for that target.

## Sub-features

- Image capability comes from the model settings override when present, otherwise the catalog value.
- The Overview sidecar card requires the experimental `visionSidecar` flag. It lists eligible enabled image-capable targets.
- The sidecar description request uses the normal router and a canonical non-streaming request. There is no universal responses-only provider requirement.
- While the sidecar is active, generated client configs mark every model image-capable, the same as `/v1/models`. Otherwise a client drops the image before it reaches Prism.
- Each image is described once per sidecar target. The daemon keeps the last 512 descriptions in memory, so a history replayed on every turn costs no new requests.
- Up to 4 descriptions run at once, newest image first. A turn waits about 21 s for them. Images still undescribed get a pending note, and their descriptions finish in the background for the next turn, even if the client disconnects.
- After a failed description the rest of that batch is not requested, and the failed images wait 60 s before the next try.
- Description failure produces an unavailable-description note for downstream input. It does not invent image content.

## How to get to it

Enable the sidecar flag on Experimental, then open Overview. Choose an eligible target and enable the sidecar. For direct image input, select an image-capable model in the client.

## Verification recipe and limits

The legacy `vision-sidecar-proof.sh` has not migrated to checked process and CDP ownership. Do not count it as a safe owned-runtime proof or run it against a shared app.

A future owned drive must verify the Overview controls through visible clicks and compare the selected target against the management API. Send the same known image to an image-capable target directly and through a text-only target with the sidecar enabled. Compare the response to facts visible in that image, not merely an HTTP 200.

Image ingress shapes and adapter behavior need separate proof. A single configured upstream does not establish a universal wire restriction.

## Gotchas

- Never edit the user's state JSON to select a target. Use generation-checked management writes against an owned daemon.
- Discover an eligible target from the current catalog. Do not hard-code a user's provider, model, or endpoint into evidence.
- Native or upstream image behavior is unavailable when its prerequisite is missing. A source read alone does not prove image inference.
