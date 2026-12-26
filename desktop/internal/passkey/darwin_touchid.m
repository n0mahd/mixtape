//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <LocalAuthentication/LocalAuthentication.h>
#import <Security/Security.h>
#include <stdlib.h>
#include <string.h>
#include <unistd.h>

void mixtapeSEDeleteKey(const char *labelUTF8) {
    if (labelUTF8 == NULL) return;
    @autoreleasepool {
        NSString *label = [NSString stringWithUTF8String:labelUTF8];
        NSDictionary *query = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassKey,
            (__bridge id)kSecAttrKeyClass: (__bridge id)kSecAttrKeyClassPrivate,
            (__bridge id)kSecAttrLabel: label,
            (__bridge id)kSecUseDataProtectionKeychain: @YES,
        };
        SecItemDelete((__bridge CFDictionaryRef)query);
    }
}

int mixtapeSEAvailable(void) {
    @autoreleasepool {
        NSString *probeLabel = [NSString stringWithFormat:@"dev.mxtp.passkey.se-probe.%d", (int)getpid()];
        NSDictionary *attrs = @{
            (__bridge id)kSecAttrKeyType: (__bridge id)kSecAttrKeyTypeECSECPrimeRandom,
            (__bridge id)kSecAttrKeySizeInBits: @256,
            (__bridge id)kSecAttrTokenID: (__bridge id)kSecAttrTokenIDSecureEnclave,
            (__bridge id)kSecUseDataProtectionKeychain: @YES,
            (__bridge id)kSecPrivateKeyAttrs: @{
                (__bridge id)kSecAttrIsPermanent: @YES,
                (__bridge id)kSecAttrLabel: probeLabel,
            },
        };
        CFErrorRef err = NULL;
        SecKeyRef key = SecKeyCreateRandomKey((__bridge CFDictionaryRef)attrs, &err);
        if (err != NULL) {
            CFRelease(err);
        }
        if (key != NULL) {
            CFRelease(key);
            mixtapeSEDeleteKey([probeLabel UTF8String]);
            return 1;
        }
        return 0;
    }
}

int mixtapeSECreateKey(const char *labelUTF8, uint8_t *pubOut65) {
    if (labelUTF8 == NULL || pubOut65 == NULL) return 0;
    @autoreleasepool {
        NSString *label = [NSString stringWithUTF8String:labelUTF8];
        CFErrorRef acErr = NULL;
        SecAccessControlRef access = SecAccessControlCreateWithFlags(
            kCFAllocatorDefault,
            kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            kSecAccessControlUserPresence | kSecAccessControlPrivateKeyUsage,
            &acErr
        );
        if (acErr != NULL) {
            CFRelease(acErr);
        }
        if (access == NULL) {
            return -1;
        }

        NSDictionary *attrs = @{
            (__bridge id)kSecAttrKeyType: (__bridge id)kSecAttrKeyTypeECSECPrimeRandom,
            (__bridge id)kSecAttrKeySizeInBits: @256,
            (__bridge id)kSecAttrTokenID: (__bridge id)kSecAttrTokenIDSecureEnclave,
            (__bridge id)kSecUseDataProtectionKeychain: @YES,
            (__bridge id)kSecPrivateKeyAttrs: @{
                (__bridge id)kSecAttrIsPermanent: @YES,
                (__bridge id)kSecAttrLabel: label,
                (__bridge id)kSecAttrAccessControl: (__bridge id)access,
            },
        };
        CFErrorRef keyErr = NULL;
        SecKeyRef privKey = SecKeyCreateRandomKey((__bridge CFDictionaryRef)attrs, &keyErr);
        CFRelease(access);
        if (keyErr != NULL) {
            CFRelease(keyErr);
        }
        if (privKey == NULL) {
            return -1;
        }

        SecKeyRef pubKey = SecKeyCopyPublicKey(privKey);
        CFRelease(privKey);
        if (pubKey == NULL) {
            return 0;
        }
        CFErrorRef expErr = NULL;
        CFDataRef rawPub = SecKeyCopyExternalRepresentation(pubKey, &expErr);
        CFRelease(pubKey);
        if (expErr != NULL) {
            CFRelease(expErr);
        }
        if (rawPub == NULL) {
            return 0;
        }
        int ok = 0;
        if (CFDataGetLength(rawPub) == 65) {
            memcpy(pubOut65, CFDataGetBytePtr(rawPub), 65);
            ok = 1;
        }
        CFRelease(rawPub);
        return ok;
    }
}

int mixtapeSESign(const char *labelUTF8, const uint8_t *payload, size_t payloadLen, uint8_t *sigOut, size_t *sigOutLen) {
    if (labelUTF8 == NULL || sigOut == NULL || sigOutLen == NULL) return 0;
    @autoreleasepool {
        NSString *label = [NSString stringWithUTF8String:labelUTF8];
        NSDictionary *query = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassKey,
            (__bridge id)kSecAttrKeyClass: (__bridge id)kSecAttrKeyClassPrivate,
            (__bridge id)kSecAttrLabel: label,
            (__bridge id)kSecUseDataProtectionKeychain: @YES,
            (__bridge id)kSecReturnRef: @YES,
        };
        CFTypeRef ref = NULL;
        OSStatus status = SecItemCopyMatching((__bridge CFDictionaryRef)query, &ref);
        if (status == errSecItemNotFound || ref == NULL) {
            return -2;
        }
        if (status != errSecSuccess) {
            if (ref != NULL) CFRelease(ref);
            return 0;
        }
        SecKeyRef privKey = (SecKeyRef)ref;
        NSData *data = [NSData dataWithBytes:payload length:payloadLen];
        CFErrorRef signErr = NULL;
        CFDataRef sig = SecKeyCreateSignature(
            privKey,
            kSecKeyAlgorithmECDSASignatureMessageX962SHA256,
            (__bridge CFDataRef)data,
            &signErr
        );
        CFRelease(privKey);
        if (signErr != NULL) {
            CFRelease(signErr);
        }
        if (sig == NULL) {
            return 0;
        }
        CFIndex len = CFDataGetLength(sig);
        int ok = 0;
        if (len > 0 && (size_t)len <= *sigOutLen) {
            memcpy(sigOut, CFDataGetBytePtr(sig), (size_t)len);
            *sigOutLen = (size_t)len;
            ok = 1;
        }
        CFRelease(sig);
        return ok;
    }
}

int mixtapeKeychainAvailable(const char *serviceUTF8) {
    if (serviceUTF8 == NULL) return 0;
    @autoreleasepool {
        NSString *svc = [NSString stringWithUTF8String:serviceUTF8];
        NSDictionary *query = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: svc,
            (__bridge id)kSecAttrAccount: @"dev.mxtp.passkey.probe",
            (__bridge id)kSecReturnData: @NO,
        };
        OSStatus st = SecItemCopyMatching((__bridge CFDictionaryRef)query, NULL);
        return (st == errSecSuccess || st == errSecItemNotFound) ? 1 : 0;
    }
}

int mixtapeKeychainSet(const char *serviceUTF8, const char *accountUTF8, const uint8_t *data, size_t dataLen) {
    if (serviceUTF8 == NULL || accountUTF8 == NULL || data == NULL || dataLen == 0) return 0;
    @autoreleasepool {
        NSString *svc = [NSString stringWithUTF8String:serviceUTF8];
        NSString *acct = [NSString stringWithUTF8String:accountUTF8];
        NSData *val = [NSData dataWithBytes:data length:dataLen];
        NSDictionary *delQuery = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: svc,
            (__bridge id)kSecAttrAccount: acct,
        };
        SecItemDelete((__bridge CFDictionaryRef)delQuery);
        NSDictionary *addQuery = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: svc,
            (__bridge id)kSecAttrAccount: acct,
            (__bridge id)kSecValueData: val,
            (__bridge id)kSecAttrAccessible: (__bridge id)kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
        };
        OSStatus st = SecItemAdd((__bridge CFDictionaryRef)addQuery, NULL);
        return st == errSecSuccess ? 1 : 0;
    }
}

int mixtapeKeychainGet(const char *serviceUTF8, const char *accountUTF8, uint8_t *outBuf, size_t *outLen) {
    if (serviceUTF8 == NULL || accountUTF8 == NULL || outBuf == NULL || outLen == NULL) return 0;
    @autoreleasepool {
        NSString *svc = [NSString stringWithUTF8String:serviceUTF8];
        NSString *acct = [NSString stringWithUTF8String:accountUTF8];
        NSDictionary *query = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: svc,
            (__bridge id)kSecAttrAccount: acct,
            (__bridge id)kSecReturnData: @YES,
            (__bridge id)kSecMatchLimit: (__bridge id)kSecMatchLimitOne,
        };
        CFTypeRef result = NULL;
        OSStatus st = SecItemCopyMatching((__bridge CFDictionaryRef)query, &result);
        if (st != errSecSuccess || result == NULL) {
            if (result != NULL) CFRelease(result);
            return 0;
        }
        CFDataRef data = (CFDataRef)result;
        CFIndex len = CFDataGetLength(data);
        int ok = 0;
        if (len > 0 && (size_t)len <= *outLen) {
            memcpy(outBuf, CFDataGetBytePtr(data), (size_t)len);
            *outLen = (size_t)len;
            ok = 1;
        }
        CFRelease(data);
        return ok;
    }
}

void mixtapeKeychainDelete(const char *serviceUTF8, const char *accountUTF8) {
    if (serviceUTF8 == NULL || accountUTF8 == NULL) return;
    @autoreleasepool {
        NSString *svc = [NSString stringWithUTF8String:serviceUTF8];
        NSString *acct = [NSString stringWithUTF8String:accountUTF8];
        NSDictionary *query = @{
            (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
            (__bridge id)kSecAttrService: svc,
            (__bridge id)kSecAttrAccount: acct,
        };
        SecItemDelete((__bridge CFDictionaryRef)query);
    }
}

int mixtapeTouchIDEvaluate(const char *reasonUTF8) {
    if (reasonUTF8 == NULL) return 0;
    @autoreleasepool {
        LAContext *ctx = [[LAContext alloc] init];
        NSError *canErr = nil;
        if (![ctx canEvaluatePolicy:LAPolicyDeviceOwnerAuthentication error:&canErr]) {
            return -1;
        }
        NSString *reason = [NSString stringWithUTF8String:reasonUTF8];
        dispatch_semaphore_t sem = dispatch_semaphore_create(0);
        __block int outcome = 0;
        [ctx evaluatePolicy:LAPolicyDeviceOwnerAuthentication
            localizedReason:reason
                      reply:^(BOOL success, NSError * _Nullable evalErr) {
                          @autoreleasepool {
                              if (success) {
                                  outcome = 1;
                              } else if (evalErr != nil &&
                                         (evalErr.code == LAErrorUserCancel ||
                                          evalErr.code == LAErrorAppCancel ||
                                          evalErr.code == LAErrorSystemCancel)) {
                                  outcome = -2;
                              } else {
                                  outcome = 0;
                              }
                              dispatch_semaphore_signal(sem);
                          }
                      }];
        long timedOut = dispatch_semaphore_wait(sem, dispatch_time(DISPATCH_TIME_NOW, (int64_t)(120 * NSEC_PER_SEC)));
        if (timedOut != 0) {
            [ctx invalidate];
            return -2;
        }
        return outcome;
    }
}
