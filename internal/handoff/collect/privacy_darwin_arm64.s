#include "textflag.h"

TEXT privacy_fgetattrlist_trampoline<>(SB),NOSPLIT,$0-0
	JMP privacy_libc_fgetattrlist(SB)
GLOBL ·privacyFgetattrlistAddr(SB), RODATA, $8
DATA ·privacyFgetattrlistAddr(SB)/8, $privacy_fgetattrlist_trampoline<>(SB)

TEXT privacy_filesec_init_trampoline<>(SB),NOSPLIT,$0-0
	JMP privacy_libc_filesec_init(SB)
GLOBL ·privacyFilesecInitAddr(SB), RODATA, $8
DATA ·privacyFilesecInitAddr(SB)/8, $privacy_filesec_init_trampoline<>(SB)

TEXT privacy_fstatx_trampoline<>(SB),NOSPLIT,$0-0
	JMP privacy_libc_fstatx_np(SB)
GLOBL ·privacyFstatxAddr(SB), RODATA, $8
DATA ·privacyFstatxAddr(SB)/8, $privacy_fstatx_trampoline<>(SB)

TEXT privacy_filesec_query_trampoline<>(SB),NOSPLIT,$0-0
	JMP privacy_libc_filesec_query_property(SB)
GLOBL ·privacyFilesecQueryAddr(SB), RODATA, $8
DATA ·privacyFilesecQueryAddr(SB)/8, $privacy_filesec_query_trampoline<>(SB)

TEXT privacy_filesec_free_trampoline<>(SB),NOSPLIT,$0-0
	JMP privacy_libc_filesec_free(SB)
GLOBL ·privacyFilesecFreeAddr(SB), RODATA, $8
DATA ·privacyFilesecFreeAddr(SB)/8, $privacy_filesec_free_trampoline<>(SB)
