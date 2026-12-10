//! `Secret<T>`: a value that can't be printed, serialised or copied by accident.

use zeroize::Zeroize;

/// A secret such as an MCP key. It has no `Debug`, `Display`, `Serialize` or `Clone`, so
/// it can't end up in a log line, a page, a JSON body or a second copy by accident, and
/// its memory is zeroed when it's dropped. The value is reached only through
/// [`Secret::expose`], at the one place it's handed on (an upstream request header, a
/// hub-run server's environment, a backup bundle).
///
/// It can be made and read:
///
/// ```
/// use mixtape_core::Secret;
/// let key = Secret::new(String::from("test-key-not-real-0001"));
/// assert_eq!(key.expose().len(), 22);
/// ```
///
/// It can't be formatted for debugging:
///
/// ```compile_fail
/// use mixtape_core::Secret;
/// let key = Secret::new(String::from("test-key-not-real-0001"));
/// let _ = format!("{key:?}");
/// ```
///
/// or for display:
///
/// ```compile_fail
/// use mixtape_core::Secret;
/// let key = Secret::new(String::from("test-key-not-real-0001"));
/// let _ = format!("{key}");
/// ```
///
/// or cloned:
///
/// ```compile_fail
/// use mixtape_core::Secret;
/// let key = Secret::new(String::from("test-key-not-real-0001"));
/// let _copy = key.clone();
/// ```
///
/// or serialised:
///
/// ```compile_fail
/// use mixtape_core::Secret;
/// let key = Secret::new(String::from("test-key-not-real-0001"));
/// let _ = serde_json::to_string(&key);
/// ```
#[allow(
    missing_debug_implementations,
    reason = "a Secret must never be printed, not even redacted by a derive"
)]
pub struct Secret<T: Zeroize>(T);

impl<T: Zeroize> Secret<T> {
    /// Wraps a value. Wrap it where it is first read, so no plain copy lives on.
    pub fn new(value: T) -> Self {
        Self(value)
    }

    /// The value itself. Call this only where the secret leaves the hub's control for
    /// its purpose; every call site is listed by a test in `mixtape-gateway`.
    #[must_use]
    pub fn expose(&self) -> &T {
        &self.0
    }
}

impl<T: Zeroize> Drop for Secret<T> {
    fn drop(&mut self) {
        self.0.zeroize();
    }
}

#[cfg(test)]
mod tests {
    use std::marker::PhantomData;

    use super::Secret;

    macro_rules! implements {
        ($ty:ty: $tr:path) => {{
            #[allow(dead_code)]
            trait Fallback {
                const IMPLS: bool = false;
            }
            struct Probe<T: ?Sized>(PhantomData<T>);
            impl<T: ?Sized> Fallback for Probe<T> {}
            #[allow(dead_code)]
            impl<T: ?Sized + $tr> Probe<T> {
                const IMPLS: bool = true;
            }
            <Probe<$ty>>::IMPLS
        }};
    }

    #[test]
    fn secret_does_not_implement_leaky_or_serde_traits() {
        assert!(implements!(String: serde::Serialize));
        assert!(!implements!(Secret<String>: std::fmt::Debug));
        assert!(!implements!(Secret<String>: std::fmt::Display));
        assert!(!implements!(Secret<String>: Clone));
        assert!(!implements!(Secret<String>: Copy));
        assert!(!implements!(Secret<String>: Default));
        assert!(!implements!(Secret<String>: PartialEq));
        assert!(!implements!(Secret<String>: serde::Serialize));
    }
}
