//go:build darwin && cgo

package keychain

/*
#cgo CFLAGS: -Wno-deprecated-declarations
#cgo LDFLAGS: -framework Security -framework CoreFoundation
#include <Security/Security.h>
#include <CoreFoundation/CoreFoundation.h>
#include <stdlib.h>

static CFMutableDictionaryRef namedQuery(SecKeychainRef keychain, CFStringRef service, CFStringRef account, Boolean add) {
	CFMutableDictionaryRef query = CFDictionaryCreateMutable(NULL, 0,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	CFDictionarySetValue(query, kSecClass, kSecClassGenericPassword);
	CFDictionarySetValue(query, kSecAttrService, service);
	if (account) CFDictionarySetValue(query, kSecAttrAccount, account);
	if (add) {
		CFDictionarySetValue(query, kSecUseKeychain, keychain);
	} else {
		const void *keychains[] = {keychain};
		CFArrayRef list = CFArrayCreate(NULL, keychains, 1, &kCFTypeArrayCallBacks);
		CFDictionarySetValue(query, kSecMatchSearchList, list);
		CFRelease(list);
	}
	return query;
}

static OSStatus writeNamed(SecKeychainRef keychain, CFStringRef service, CFStringRef account,
		CFStringRef provider, CFDataRef value) {
	CFMutableDictionaryRef item = namedQuery(keychain, service, account, true);
	CFDictionarySetValue(item, kSecValueData, value);
	CFDictionarySetValue(item, kSecAttrComment, provider);
	OSStatus status = SecItemAdd(item, NULL);
	CFRelease(item);
	if (status != errSecDuplicateItem) return status;

	CFMutableDictionaryRef query = namedQuery(keychain, service, account, false);
	const void *keys[] = {kSecValueData, kSecAttrComment};
	const void *values[] = {value, provider};
	CFDictionaryRef changes = CFDictionaryCreate(NULL, keys, values, 2,
		&kCFTypeDictionaryKeyCallBacks, &kCFTypeDictionaryValueCallBacks);
	status = SecItemUpdate(query, changes);
	CFRelease(changes);
	CFRelease(query);
	return status;
}

static OSStatus lookupNamed(SecKeychainRef keychain, CFStringRef service, CFStringRef account,
		CFStringRef provider, CFTypeRef *result) {
	CFMutableDictionaryRef query = namedQuery(keychain, service, account, false);
	if (provider) CFDictionarySetValue(query, kSecAttrComment, provider);
	if (account) {
		CFDictionarySetValue(query, kSecReturnData, kCFBooleanTrue);
	} else {
		CFDictionarySetValue(query, kSecReturnAttributes, kCFBooleanTrue);
		CFDictionarySetValue(query, kSecMatchLimit, kSecMatchLimitAll);
	}
	OSStatus status = SecItemCopyMatching(query, result);
	CFRelease(query);
	return status;
}

static OSStatus removeNamed(SecKeychainRef keychain, CFStringRef service, CFStringRef account) {
	CFMutableDictionaryRef query = namedQuery(keychain, service, account, false);
	OSStatus status = SecItemDelete(query);
	CFRelease(query);
	return status;
}

static Boolean readAttribute(CFDictionaryRef item, CFStringRef attribute, char *buffer, CFIndex size) {
	CFTypeRef value = CFDictionaryGetValue(item, attribute);
	return value && CFGetTypeID(value) == CFStringGetTypeID() &&
		CFStringGetCString(value, buffer, size, kCFStringEncodingUTF8);
}

static double readDate(CFDictionaryRef item, CFStringRef attribute) {
	CFTypeRef value = CFDictionaryGetValue(item, attribute);
	if (!value || CFGetTypeID(value) != CFDateGetTypeID()) return 0;
	return CFDateGetAbsoluteTime(value) + kCFAbsoluteTimeIntervalSince1970;
}
*/
import "C"

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
	"unsafe"

	"github.com/RabbITCybErSeC/beetle-box/internal/domain"
	"github.com/RabbITCybErSeC/beetle-box/internal/secrets"
)

var disableKeychainInteraction = sync.OnceValue(func() C.OSStatus {
	return C.SecKeychainSetUserInteractionAllowed(0)
})

func (store *Store) setNamedCredential(ctx context.Context, ref secrets.SecretRef, value domain.SecretValue) error {
	if !scopedIdentPattern.MatchString(ref.Provider) {
		return invalidRefError("invalid credential provider")
	}
	return store.withNamedKeychain(ctx, ref.Name, func(keychain C.SecKeychainRef, service, account C.CFStringRef) error {
		provider := keychainString(ref.Provider)
		defer C.CFRelease(C.CFTypeRef(provider))
		raw := value.Expose()
		data := C.CFDataCreate(C.kCFAllocatorDefault, (*C.UInt8)(unsafe.Pointer(unsafe.StringData(raw))), C.CFIndex(len(raw)))
		defer C.CFRelease(C.CFTypeRef(data))
		return namedStatus(C.writeNamed(keychain, service, account, provider, data))
	})
}

func (store *Store) readNamedCredential(ctx context.Context, ref secrets.SecretRef) (domain.SecretValue, error) {
	var value domain.SecretValue
	err := store.withNamedKeychain(ctx, ref.Name, func(keychain C.SecKeychainRef, service, account C.CFStringRef) error {
		// Matching the provider keeps a re-stored name from feeding another provider's route.
		var provider C.CFStringRef
		if ref.Provider != "" {
			provider = keychainString(ref.Provider)
			defer C.CFRelease(C.CFTypeRef(provider))
		}
		var result C.CFTypeRef
		if err := namedStatus(C.lookupNamed(keychain, service, account, provider, &result)); err != nil {
			return err
		}
		defer C.CFRelease(result)
		data := C.CFDataRef(result)
		value = domain.NewSecret(C.GoStringN((*C.char)(unsafe.Pointer(C.CFDataGetBytePtr(data))), C.int(C.CFDataGetLength(data))))
		return nil
	})
	return value, err
}

func (store *Store) deleteNamedCredential(ctx context.Context, ref secrets.SecretRef) error {
	return store.withNamedKeychain(ctx, ref.Name, func(keychain C.SecKeychainRef, service, account C.CFStringRef) error {
		status := C.removeNamed(keychain, service, account)
		if status == C.errSecItemNotFound {
			return nil
		}
		return namedStatus(status)
	})
}

func (store *Store) listNamedCredentials(ctx context.Context) ([]secrets.SecretMeta, error) {
	result := make([]secrets.SecretMeta, 0)
	err := store.withNamedKeychain(ctx, "", func(keychain C.SecKeychainRef, service, account C.CFStringRef) error {
		var items C.CFTypeRef
		var anyProvider C.CFStringRef
		status := C.lookupNamed(keychain, service, account, anyProvider, &items)
		if status == C.errSecItemNotFound {
			return nil
		}
		if err := namedStatus(status); err != nil {
			return err
		}
		defer C.CFRelease(items)
		array := C.CFArrayRef(items)
		for index := C.CFIndex(0); index < C.CFArrayGetCount(array); index++ {
			item := C.CFDictionaryRef(uintptr(C.CFArrayGetValueAtIndex(array, index)))
			var name, provider [128]C.char
			if C.readAttribute(item, C.kSecAttrAccount, &name[0], C.CFIndex(len(name))) == 0 ||
				C.readAttribute(item, C.kSecAttrComment, &provider[0], C.CFIndex(len(provider))) == 0 {
				continue
			}
			result = append(result, secrets.SecretMeta{
				Ref:       secrets.SecretRef{Scope: secrets.CredentialScope, Name: C.GoString(&name[0]), Provider: C.GoString(&provider[0])},
				CreatedAt: time.Unix(int64(C.readDate(item, C.kSecAttrCreationDate)), 0).UTC(),
				UpdatedAt: time.Unix(int64(C.readDate(item, C.kSecAttrModificationDate)), 0).UTC(),
			})
		}
		slices.SortFunc(result, compareSecretMeta)
		return nil
	})
	return result, err
}

func (store *Store) withNamedKeychain(ctx context.Context, name string,
	run func(C.SecKeychainRef, C.CFStringRef, C.CFStringRef) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	// Disabling interaction in this process also prevents access-control prompts for locked items.
	if err := namedStatus(disableKeychainInteraction()); err != nil {
		return err
	}
	var keychain C.SecKeychainRef
	if err := namedStatus(C.SecKeychainCopyDefault(&keychain)); err != nil {
		return err
	}
	defer C.CFRelease(C.CFTypeRef(keychain))
	var access C.SecKeychainStatus
	if err := namedStatus(C.SecKeychainGetStatus(keychain, &access)); err != nil {
		return err
	}
	if access&C.kSecUnlockStateStatus == 0 {
		return namedStatus(C.errSecInteractionNotAllowed)
	}
	service := keychainString(store.credentialService)
	defer C.CFRelease(C.CFTypeRef(service))
	var account C.CFStringRef
	if name != "" {
		account = keychainString(name)
		defer C.CFRelease(C.CFTypeRef(account))
	}
	return run(keychain, service, account)
}

func keychainString(value string) C.CFStringRef {
	raw := C.CString(value)
	defer C.free(unsafe.Pointer(raw))
	return C.CFStringCreateWithCString(C.kCFAllocatorDefault, raw, C.kCFStringEncodingUTF8)
}

func namedStatus(status C.OSStatus) error {
	switch status {
	case C.errSecSuccess:
		return nil
	case C.errSecItemNotFound:
		return &domain.AppError{Code: "SECRET_NOT_FOUND", Message: "credential not found in the Keychain", ExitCode: domain.ExitError}
	case C.errSecInteractionNotAllowed, C.errSecAuthFailed, C.errSecInteractionRequired:
		return &domain.AppError{Code: "KEYCHAIN_LOCKED", Message: "credential is not accessible without Keychain interaction",
			NextStep: "unlock the Keychain and authorize Beetle Box before retrying", ExitCode: domain.ExitPrerequisiteError}
	default:
		return unavailableNamedKeychain(fmt.Sprintf("macOS Keychain operation failed (%d)", status))
	}
}
