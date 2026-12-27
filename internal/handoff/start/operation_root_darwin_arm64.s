#include "textflag.h"

TEXT root_privacy_fgetattrlist_trampoline<>(SB),NOSPLIT,$0-0
	JMP root_privacy_libc_fgetattrlist(SB)
GLOBL ·rootPrivacyFgetattrlistAddr(SB), RODATA, $8
DATA ·rootPrivacyFgetattrlistAddr(SB)/8, $root_privacy_fgetattrlist_trampoline<>(SB)

TEXT root_privacy_filesec_init_trampoline<>(SB),NOSPLIT,$0-0
	JMP root_privacy_libc_filesec_init(SB)
GLOBL ·rootPrivacyFilesecInitAddr(SB), RODATA, $8
DATA ·rootPrivacyFilesecInitAddr(SB)/8, $root_privacy_filesec_init_trampoline<>(SB)

TEXT root_privacy_fstatx_trampoline<>(SB),NOSPLIT,$0-0
	JMP root_privacy_libc_fstatx_np(SB)
GLOBL ·rootPrivacyFstatxAddr(SB), RODATA, $8
DATA ·rootPrivacyFstatxAddr(SB)/8, $root_privacy_fstatx_trampoline<>(SB)

TEXT root_privacy_filesec_query_trampoline<>(SB),NOSPLIT,$0-0
	JMP root_privacy_libc_filesec_query_property(SB)
GLOBL ·rootPrivacyFilesecQueryAddr(SB), RODATA, $8
DATA ·rootPrivacyFilesecQueryAddr(SB)/8, $root_privacy_filesec_query_trampoline<>(SB)

TEXT root_privacy_filesec_free_trampoline<>(SB),NOSPLIT,$0-0
	JMP root_privacy_libc_filesec_free(SB)
GLOBL ·rootPrivacyFilesecFreeAddr(SB), RODATA, $8
DATA ·rootPrivacyFilesecFreeAddr(SB)/8, $root_privacy_filesec_free_trampoline<>(SB)
