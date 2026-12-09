/*
 * This file is part of the KubeVirt project
 *
 * Licensed under the Apache License, Version 2.0 (the "License");
 * you may not use this file except in compliance with the License.
 * You may obtain a copy of the License at
 *
 *     http://www.apache.org/licenses/LICENSE-2.0
 *
 * Unless required by applicable law or agreed to in writing, software
 * distributed under the License is distributed on an "AS IS" BASIS,
 * WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
 * See the License for the specific language governing permissions and
 * limitations under the License.
 *
 * Copyright The KubeVirt Authors.
 *
 */

package cache

import (
	"fmt"

	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"

	"kubevirt.io/client-go/log"

	"kubevirt.io/kubevirt/pkg/virt-launcher/virtwrap/api"
)

// DomainUID returns the VMI UID a domain belongs to. The KubeVirt metadata
// UID is authoritative; the object UID is a fallback for domains that were
// built without metadata.
func DomainUID(domain *api.Domain) types.UID {
	if domain == nil {
		return ""
	}
	if uid := domain.Spec.Metadata.KubeVirt.UID; uid != "" {
		return uid
	}
	return domain.ObjectMeta.UID
}

// DeleteDomainIfUID removes the cached domain namespace/name only when it
// belongs to the VMI incarnation expectedUID. The domain cache is keyed by
// namespace/name alone, so an unconditional delete issued while cleaning up an
// older incarnation would drop the domain of a newer incarnation that reuses
// the name. A cached domain without any UID is treated as matching, because
// its owner is unknown and keeping it would leak the entry.
//
// It returns whether the domain was deleted and the UID of the cached domain,
// if any. An absent domain is not an error.
//
// The lookup and the delete are not atomic: the domain informer, the only
// other writer of the store, could add a newer incarnation's domain in
// between. That needs the newer incarnation to register its ghost record,
// have its launcher synced and deliver a domain event inside that window,
// which the ghost record of the incarnation being cleaned up prevents for as
// long as it exists.
func DeleteDomainIfUID(store cache.Store, namespace string, name string, expectedUID types.UID) (deleted bool, cachedUID types.UID, err error) {
	key := namespace + "/" + name
	obj, exists, err := store.GetByKey(key)
	if err != nil {
		return false, "", err
	}
	if !exists {
		return false, "", nil
	}

	domain, ok := obj.(*api.Domain)
	if !ok {
		return false, "", fmt.Errorf("unexpected object of type %T in domain cache for key %s", obj, key)
	}

	cachedUID = DomainUID(domain)
	if cachedUID != "" && cachedUID != expectedUID {
		return false, cachedUID, nil
	}

	if err := store.Delete(domain); err != nil {
		return false, cachedUID, err
	}
	return true, cachedUID, nil
}

// isStaleIncarnationEvent reports whether a domain event was sent by a VMI
// incarnation other than the one that currently owns namespace/name on this
// node. The ghost record is the source of truth for that owner: it is
// registered before a launcher is synced and removed, by UID, only once that
// incarnation's cleanup has run. Events whose UID cannot be determined, or
// for names without a ghost record, are not judged stale.
func (store *GhostRecordStore) isStaleIncarnationEvent(event watch.Event) (stale bool, eventUID types.UID, ownerUID types.UID) {
	if store == nil {
		return false, "", ""
	}
	domain, ok := event.Object.(*api.Domain)
	if !ok {
		return false, "", ""
	}

	eventUID = DomainUID(domain)
	if eventUID == "" {
		return false, "", ""
	}

	record, exists := store.Get(domain.ObjectMeta.Namespace, domain.ObjectMeta.Name)
	if !exists || record.UID == eventUID {
		return false, eventUID, record.UID
	}
	return true, eventUID, record.UID
}

// filterStaleIncarnationEvent returns false, and logs, when the event belongs
// to an older (or otherwise foreign) incarnation and must not reach the
// domain cache: a late Modified would overwrite the newer incarnation's
// domain, and a late Deleted would remove it.
func (store *GhostRecordStore) filterStaleIncarnationEvent(event watch.Event) bool {
	stale, eventUID, ownerUID := store.isStaleIncarnationEvent(event)
	if !stale {
		return true
	}
	domain := event.Object.(*api.Domain)
	log.Log.Object(domain).V(2).Infof(
		"Dropping %s domain event from VMI incarnation %s: namespace/name is owned by incarnation %s",
		event.Type, eventUID, ownerUID)
	return false
}
