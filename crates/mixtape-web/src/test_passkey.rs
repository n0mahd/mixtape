//! A software passkey for tests: answers the hub's WebAuthn options the way a browser and
//! authenticator do (`none` attestation, user present and verified), so tests can enrol
//! and sign in through the real routes.

use p256::ecdsa::SigningKey;
use p256::ecdsa::signature::Signer as _;
use serde_json::{Value, json};
use sha2::{Digest as _, Sha256};

use mixtape_signer::b64url;

/// The kind of key an authenticator makes.
#[derive(Clone, Copy, Debug, PartialEq, Eq)]
pub enum Kind {
    Es256,
    /// RSA (COSE RS256): enrols with WebAuthn, but can't sign updates.
    Rs256,
}

#[derive(Debug)]
pub struct Authenticator {
    key: SigningKey,
    pub cred_id: Vec<u8>,
    counter: u32,
    kind: Kind,
    origin: String,
}

/// A minimal CBOR writer: unsigned and negative integers, bytes, text and maps.
fn head(out: &mut Vec<u8>, major: u8, n: u64) {
    let m = major << 5;
    match n {
        0..=23 => out.push(m | u8::try_from(n).unwrap()),
        24..=0xff => out.extend([m | 0x18, u8::try_from(n).unwrap()]),
        0x100..=0xffff => {
            out.push(m | 0x19);
            out.extend(u16::try_from(n).unwrap().to_be_bytes());
        }
        _ => {
            out.push(m | 0x1a);
            out.extend(u32::try_from(n).unwrap().to_be_bytes());
        }
    }
}

fn int(out: &mut Vec<u8>, n: i64) {
    if n >= 0 {
        head(out, 0, n.unsigned_abs());
    } else {
        head(out, 1, (-1 - n).unsigned_abs());
    }
}

fn bytes(out: &mut Vec<u8>, b: &[u8]) {
    head(out, 2, b.len() as u64);
    out.extend_from_slice(b);
}

fn text(out: &mut Vec<u8>, t: &str) {
    head(out, 3, t.len() as u64);
    out.extend_from_slice(t.as_bytes());
}

fn challenge_of(options: &Value) -> Vec<u8> {
    let c = options["publicKey"]["challenge"].as_str().unwrap();
    crate::distribute::decode_b64(c).unwrap()
}

fn rp_id(origin: &str) -> String {
    mixtape_signer::Url::parse(origin)
        .unwrap()
        .host_str()
        .unwrap()
        .to_owned()
}

impl Authenticator {
    pub fn new(seed: u8, kind: Kind, origin: &str) -> Self {
        Self {
            key: SigningKey::from_slice(&[seed; 32]).unwrap(),
            cred_id: vec![seed; 16],
            counter: 0,
            kind,
            origin: origin.to_owned(),
        }
    }

    fn client_data(&self, kind: &str, challenge: &[u8]) -> String {
        format!(
            r#"{{"type":"{kind}","challenge":"{}","origin":"{}","crossOrigin":false}}"#,
            b64url(challenge),
            self.origin
        )
    }

    fn cose_key(&self) -> Vec<u8> {
        let mut out = Vec::new();
        match self.kind {
            Kind::Es256 => {
                let point = self.key.verifying_key().to_sec1_point(false);
                let raw = point.as_bytes();
                head(&mut out, 5, 5);
                int(&mut out, 1);
                int(&mut out, 2);
                int(&mut out, 3);
                int(&mut out, -7);
                int(&mut out, -1);
                int(&mut out, 1);
                int(&mut out, -2);
                bytes(&mut out, &raw[1..33]);
                int(&mut out, -3);
                bytes(&mut out, &raw[33..65]);
            }
            Kind::Rs256 => {
                let mut n = vec![0xc5u8; 256];
                n[255] = 0x01;
                head(&mut out, 5, 4);
                int(&mut out, 1);
                int(&mut out, 3);
                int(&mut out, 3);
                int(&mut out, -257);
                int(&mut out, -1);
                bytes(&mut out, &n);
                int(&mut out, -2);
                bytes(&mut out, &[1, 0, 1]);
            }
        }
        out
    }

    /// Answers `navigator.credentials.create` for the hub's enrolment options.
    pub fn register(&mut self, options: &Value) -> Value {
        let client = self.client_data("webauthn.create", &challenge_of(options));
        let mut auth = Sha256::digest(rp_id(&self.origin).as_bytes()).to_vec();
        auth.push(0x45); // user present, user verified, attested credential data
        auth.extend(self.counter.to_be_bytes());
        auth.extend([0u8; 16]);
        auth.extend(u16::try_from(self.cred_id.len()).unwrap().to_be_bytes());
        auth.extend(&self.cred_id);
        auth.extend(self.cose_key());
        let mut att = Vec::new();
        head(&mut att, 5, 3);
        text(&mut att, "fmt");
        text(&mut att, "none");
        text(&mut att, "attStmt");
        head(&mut att, 5, 0);
        text(&mut att, "authData");
        bytes(&mut att, &auth);
        json!({
            "id": b64url(&self.cred_id),
            "rawId": b64url(&self.cred_id),
            "type": "public-key",
            "extensions": {},
            "response": {
                "attestationObject": b64url(&att),
                "clientDataJSON": b64url(client.as_bytes()),
            }
        })
    }

    /// Answers `navigator.credentials.get` for the hub's sign-in options.
    pub fn assert(&mut self, options: &Value) -> Value {
        self.counter += 1;
        let client = self.client_data("webauthn.get", &challenge_of(options));
        let mut auth = Sha256::digest(rp_id(&self.origin).as_bytes()).to_vec();
        auth.push(0x05); // user present, user verified
        auth.extend(self.counter.to_be_bytes());
        let mut message = auth.clone();
        message.extend_from_slice(&Sha256::digest(client.as_bytes()));
        let sig: p256::ecdsa::Signature = self.key.sign(&message);
        json!({
            "id": b64url(&self.cred_id),
            "rawId": b64url(&self.cred_id),
            "type": "public-key",
            "extensions": {},
            "response": {
                "authenticatorData": b64url(&auth),
                "clientDataJSON": b64url(client.as_bytes()),
                "signature": b64url(sig.to_der().as_bytes()),
                "userHandle": null,
            }
        })
    }

    /// The passkey as an owner key machines trust.
    pub fn owner_key(&self) -> mixtape_core::release::OwnerKey {
        let point = self.key.verifying_key().to_sec1_point(false);
        mixtape_core::release::OwnerKey {
            credential_id: self.id(),
            alg: "es256".to_owned(),
            public_key: b64url(point.as_bytes()),
            name: "Test key".to_owned(),
        }
    }

    /// Signs an update's manifest the way Send does, and returns it checked.
    pub fn verified_release(
        &mut self,
        manifest: &mixtape_core::release::Manifest,
    ) -> mixtape_verify::VerifiedRelease {
        let bytes = serde_json::to_vec(manifest).unwrap();
        let options = json!({ "publicKey": { "challenge": b64url(&Sha256::digest(&bytes)) } });
        let a = self.assert(&options);
        let r = &a["response"];
        let text = |v: &Value| v.as_str().unwrap().to_owned();
        let signed = mixtape_core::release::SignedRelease::owner(
            manifest.number,
            b64url(&bytes),
            mixtape_core::release::Signature {
                credential_id: text(&a["id"]),
                authenticator_data: text(&r["authenticatorData"]),
                client_data_json: text(&r["clientDataJSON"]),
                signature: text(&r["signature"]),
            },
        );
        let rp_id = rp_id(&self.origin);
        let hub = mixtape_verify::Hub {
            origin: &self.origin,
            rp_id: &rp_id,
        };
        mixtape_verify::verify_release(signed, &[self.owner_key()], &hub).unwrap()
    }

    /// The credential id as the hub shows it.
    pub fn id(&self) -> String {
        b64url(&self.cred_id)
    }
}

#[cfg(test)]
mod go_parity_tests {
    use std::path::{Path, PathBuf};

    use mixtape_core::release::Signature as Assertion;
    use mixtape_signer::{RegisterPublicKeyCredential, Signer, Url};
    use mixtape_verify::{Expected, verify};
    use serde::{Deserialize, Serialize};
    use serde_json::json;

    use super::{Authenticator, Kind, b64url};

    #[derive(Debug, Serialize, Deserialize)]
    struct PasskeysExpected {
        schema_version: u32,
        synthetic_only: bool,
        origin: String,
        rp_id: String,
        user_id: String,
        keys: Vec<ExpectedPasskey>,
        sample_assertion: SampleAssertion,
    }

    #[derive(Debug, Serialize, Deserialize)]
    struct ExpectedPasskey {
        cred_id_b64url: String,
        cred_id_hex: String,
        name: String,
        alg: String,
        public_key_sec1_b64url: String,
        public_key_sec1_hex: String,
        sign_count: u32,
        added: u64,
        last_used: Option<u64>,
        added_by: Option<String>,
        announced: bool,
    }

    #[derive(Debug, Serialize, Deserialize)]
    struct SampleAssertion {
        challenge_hex: String,
        assertion: Assertion,
    }

    fn fixture_path(name: &str) -> PathBuf {
        Path::new(env!("CARGO_MANIFEST_DIR"))
            .join("../../testdata/go-parity")
            .join(name)
    }

    fn to_hex(bytes: &[u8]) -> String {
        use std::fmt::Write as _;
        let mut out = String::with_capacity(bytes.len() * 2);
        for b in bytes {
            let _ = write!(out, "{b:02x}");
        }
        out
    }

    fn from_hex(s: &str) -> Vec<u8> {
        assert!(s.len().is_multiple_of(2));
        (0..s.len())
            .step_by(2)
            .map(|i| u8::from_str_radix(&s[i..i + 2], 16).unwrap())
            .collect()
    }

    #[test]
    #[ignore = "run explicitly to regenerate testdata/go-parity/passkeys_store.json and passkeys_expected.json"]
    fn generate_passkeys_store_golden_vector() {
        let origin_str = "https://hub.example.ts.net:7443";
        let rp_id = "hub.example.ts.net";
        let origin = Url::parse(origin_str).unwrap();

        let tmp = tempfile::tempdir().unwrap();
        let signer = Signer::open(&origin, tmp.path()).unwrap();
        let (options, state) = signer.start_enrol().unwrap();
        let options_val = serde_json::to_value(&options).unwrap();

        let mut auth = Authenticator::new(0x11, Kind::Es256, origin_str);
        let reg_val = auth.register(&options_val);
        let reg: RegisterPublicKeyCredential = serde_json::from_value(reg_val).unwrap();
        let info = signer
            .finish_enrol(&reg, &state, "Synthetic Test Passkey", "setup link")
            .unwrap();
        signer.record_assertion_use(&info.id, 7).unwrap();

        let store_bytes = std::fs::read(tmp.path().join("passkeys.json")).unwrap();
        let store_json: serde_json::Value = serde_json::from_slice(&store_bytes).unwrap();
        let user_id = store_json["user_id"].as_str().unwrap().to_owned();
        let announced = store_json["keys"][0]["announced"].as_bool().unwrap();

        let owner_keys = signer.owner_keys();
        assert_eq!(owner_keys.len(), 1);
        let key_infos = signer.keys();
        assert_eq!(key_infos.len(), 1);

        let sec1_bytes = crate::distribute::decode_b64(&owner_keys[0].public_key).unwrap();
        assert_eq!(sec1_bytes.len(), 65);
        assert_eq!(sec1_bytes[0], 0x04);

        // Produce one real assertion from this exact enrolled passkey (counter = 8).
        auth.counter = 7;
        let challenge = b"mixtape-go-parity-passkey-chal01".to_vec();
        let assert_opts = json!({ "publicKey": { "challenge": b64url(&challenge) } });
        let raw_assert = auth.assert(&assert_opts);
        let resp = &raw_assert["response"];
        let assertion = Assertion {
            credential_id: raw_assert["id"].as_str().unwrap().to_owned(),
            authenticator_data: resp["authenticatorData"].as_str().unwrap().to_owned(),
            client_data_json: resp["clientDataJSON"].as_str().unwrap().to_owned(),
            signature: resp["signature"].as_str().unwrap().to_owned(),
        };

        let expected = PasskeysExpected {
            schema_version: 1,
            synthetic_only: true,
            origin: origin_str.to_owned(),
            rp_id: rp_id.to_owned(),
            user_id,
            keys: vec![ExpectedPasskey {
                cred_id_b64url: owner_keys[0].credential_id.clone(),
                cred_id_hex: to_hex(&auth.cred_id),
                name: owner_keys[0].name.clone(),
                alg: owner_keys[0].alg.clone(),
                public_key_sec1_b64url: owner_keys[0].public_key.clone(),
                public_key_sec1_hex: to_hex(&sec1_bytes),
                sign_count: 7,
                added: key_infos[0].added,
                last_used: key_infos[0].last_used,
                added_by: key_infos[0].added_by.clone(),
                announced,
            }],
            sample_assertion: SampleAssertion {
                challenge_hex: to_hex(&challenge),
                assertion,
            },
        };

        let store_path = fixture_path("passkeys_store.json");
        std::fs::create_dir_all(store_path.parent().unwrap()).unwrap();
        let mut store_out = store_bytes;
        if !store_out.ends_with(b"\n") {
            store_out.push(b'\n');
        }
        std::fs::write(&store_path, store_out).unwrap();

        let mut exp_json = serde_json::to_string_pretty(&expected).unwrap();
        exp_json.push('\n');
        std::fs::write(fixture_path("passkeys_expected.json"), exp_json).unwrap();
    }

    #[test]
    fn committed_passkeys_store_sample_assertion_verifies() {
        let store_bytes = std::fs::read(fixture_path("passkeys_store.json"))
            .expect("read testdata/go-parity/passkeys_store.json");
        let exp_raw = std::fs::read_to_string(fixture_path("passkeys_expected.json"))
            .expect("read testdata/go-parity/passkeys_expected.json");
        let expected: PasskeysExpected =
            serde_json::from_str(&exp_raw).expect("parse passkeys_expected.json");

        let tmp = tempfile::tempdir().unwrap();
        std::fs::write(tmp.path().join("passkeys.json"), &store_bytes).unwrap();
        let signer = Signer::open(&Url::parse(&expected.origin).unwrap(), tmp.path()).unwrap();
        let owner_keys = signer.owner_keys();
        assert_eq!(owner_keys.len(), 1);
        assert_eq!(owner_keys[0].credential_id, expected.keys[0].cred_id_b64url);
        assert_eq!(
            owner_keys[0].public_key,
            expected.keys[0].public_key_sec1_b64url
        );

        let challenge = from_hex(&expected.sample_assertion.challenge_hex);
        verify(
            &expected.sample_assertion.assertion,
            &owner_keys,
            &Expected {
                rp_id: &expected.rp_id,
                origin: &expected.origin,
                challenge: &challenge,
            },
        )
        .expect("enrolled passkey assertion must verify");
    }
}
