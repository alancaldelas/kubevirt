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
	"context"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/watch"
	"k8s.io/client-go/tools/cache"

	"kubevirt.io/kubevirt/pkg/virt-launcher/virtwrap/api"
)

const (
	testNamespace = "test-ns"
	testName      = "test-vmi"
	oldUID        = types.UID("old-uid")
	newUID        = types.UID("new-uid")
)

func newTestDomain(uid types.UID) *api.Domain {
	domain := api.NewMinimalDomainWithNS(testNamespace, testName)
	domain.Spec.Metadata.KubeVirt.UID = uid
	domain.ObjectMeta.UID = uid
	return domain
}

func cachedDomainUID(store cache.Store) (types.UID, bool) {
	obj, exists, err := store.GetByKey(testNamespace + "/" + testName)
	Expect(err).ToNot(HaveOccurred())
	if !exists {
		return "", false
	}
	return DomainUID(obj.(*api.Domain)), true
}

var _ = Describe("Domain cache UID safety", func() {
	var store cache.Store
	var ghostRecords *GhostRecordStore

	BeforeEach(func() {
		store = cache.NewStore(cache.DeletionHandlingMetaNamespaceKeyFunc)
		ghostRecords = InitializeGhostRecordCache(NewIterableCheckpointManager(GinkgoT().TempDir(), GinkgoT().TempDir()))
	})

	Context("DomainUID", func() {
		It("should prefer the KubeVirt metadata UID", func() {
			domain := newTestDomain(newUID)
			domain.ObjectMeta.UID = "other"
			Expect(DomainUID(domain)).To(Equal(newUID))
		})

		It("should fall back to the object UID", func() {
			domain := newTestDomain("")
			domain.ObjectMeta.UID = oldUID
			Expect(DomainUID(domain)).To(Equal(oldUID))
		})

		It("should return an empty UID for a nil domain", func() {
			Expect(DomainUID(nil)).To(BeEmpty())
		})
	})

	Context("DeleteDomainIfUID", func() {
		It("should delete the domain of the expected incarnation", func() {
			Expect(store.Add(newTestDomain(oldUID))).To(Succeed())

			deleted, cachedUID, err := DeleteDomainIfUID(store, testNamespace, testName, oldUID)
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted).To(BeTrue())
			Expect(cachedUID).To(Equal(oldUID))
			_, exists := cachedDomainUID(store)
			Expect(exists).To(BeFalse())
		})

		It("should keep the domain of a newer incarnation with the same name", func() {
			Expect(store.Add(newTestDomain(newUID))).To(Succeed())

			deleted, cachedUID, err := DeleteDomainIfUID(store, testNamespace, testName, oldUID)
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted).To(BeFalse())
			Expect(cachedUID).To(Equal(newUID))
			uid, exists := cachedDomainUID(store)
			Expect(exists).To(BeTrue())
			Expect(uid).To(Equal(newUID))
		})

		It("should keep a domain with a UID when the expected UID is empty", func() {
			Expect(store.Add(newTestDomain(newUID))).To(Succeed())

			deleted, _, err := DeleteDomainIfUID(store, testNamespace, testName, "")
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted).To(BeFalse())
			_, exists := cachedDomainUID(store)
			Expect(exists).To(BeTrue())
		})

		It("should delete a domain without any UID", func() {
			Expect(store.Add(newTestDomain(""))).To(Succeed())

			deleted, cachedUID, err := DeleteDomainIfUID(store, testNamespace, testName, oldUID)
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted).To(BeTrue())
			Expect(cachedUID).To(BeEmpty())
			_, exists := cachedDomainUID(store)
			Expect(exists).To(BeFalse())
		})

		It("should treat an absent domain as success", func() {
			deleted, cachedUID, err := DeleteDomainIfUID(store, testNamespace, testName, oldUID)
			Expect(err).ToNot(HaveOccurred())
			Expect(deleted).To(BeFalse())
			Expect(cachedUID).To(BeEmpty())
		})
	})

	Context("stale incarnation event filter", func() {
		DescribeTable("should drop events from an older incarnation once a newer one owns the name",
			func(eventType watch.EventType) {
				Expect(ghostRecords.Add(testNamespace, testName, "/path/to/new.sock", newUID)).To(Succeed())

				Expect(ghostRecords.filterStaleIncarnationEvent(watch.Event{Type: eventType, Object: newTestDomain(oldUID)})).To(BeFalse())
				Expect(ghostRecords.filterStaleIncarnationEvent(watch.Event{Type: eventType, Object: newTestDomain(newUID)})).To(BeTrue())
			},
			Entry("Added", watch.Added),
			Entry("Modified", watch.Modified),
			Entry("Deleted", watch.Deleted),
		)

		It("should pass events for a name without a ghost record", func() {
			Expect(ghostRecords.filterStaleIncarnationEvent(watch.Event{Type: watch.Deleted, Object: newTestDomain(oldUID)})).To(BeTrue())
		})

		It("should pass events whose UID is unknown", func() {
			Expect(ghostRecords.Add(testNamespace, testName, "/path/to/new.sock", newUID)).To(Succeed())
			Expect(ghostRecords.filterStaleIncarnationEvent(watch.Event{Type: watch.Modified, Object: newTestDomain("")})).To(BeTrue())
		})

		It("should pass events when no ghost record store is set", func() {
			var noStore *GhostRecordStore
			Expect(noStore.filterStaleIncarnationEvent(watch.Event{Type: watch.Modified, Object: newTestDomain(oldUID)})).To(BeTrue())
		})

		It("should pass events that do not carry a domain", func() {
			Expect(ghostRecords.Add(testNamespace, testName, "/path/to/new.sock", newUID)).To(Succeed())
			Expect(ghostRecords.filterStaleIncarnationEvent(watch.Event{Type: watch.Error})).To(BeTrue())
		})

		It("should not let a late Deleted event of an older incarnation remove the newer domain", func() {
			Expect(ghostRecords.Add(testNamespace, testName, "/path/to/new.sock", newUID)).To(Succeed())

			d := &domainWatcher{result: make(chan watch.Event, 10), ghostRecordStore: ghostRecords}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()

			runServer := func(ctx context.Context, c chan watch.Event) error {
				c <- watch.Event{Type: watch.Added, Object: newTestDomain(newUID)}
				c <- watch.Event{Type: watch.Modified, Object: newTestDomain(oldUID)}
				c <- watch.Event{Type: watch.Deleted, Object: newTestDomain(oldUID)}
				c <- watch.Event{Type: watch.Modified, Object: newTestDomain(newUID)}
				<-ctx.Done()
				return nil
			}
			d.wg.Add(1)
			go d.worker(ctx, runServer, time.Hour, 3600)

			var received []watch.Event
			Eventually(func() []watch.Event {
				for {
					select {
					case event := <-d.result:
						received = append(received, event)
					default:
						return received
					}
				}
			}, time.Second).Should(HaveLen(2))
			Consistently(d.result, 200*time.Millisecond).ShouldNot(Receive())

			for _, event := range received {
				Expect(DomainUID(event.Object.(*api.Domain))).To(Equal(newUID))
				Expect(store.Update(event.Object)).To(Succeed())
			}
			uid, exists := cachedDomainUID(store)
			Expect(exists).To(BeTrue())
			Expect(uid).To(Equal(newUID))

			cancel()
			d.wg.Wait()
		})
	})
})
