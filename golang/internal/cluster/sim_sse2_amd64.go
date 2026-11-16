//go:build amd64 && cgo

package cluster

/*
#cgo CFLAGS: -O3 -msse2
#include <emmintrin.h>
#include <stddef.h>

// sim_upper_sse2 computes the symmetric float32 cosine matrix on a single CPU
// thread using x86-64-v1 mandatory baseline SSE2 instructions only (no AVX/FMA,
// safe on every amd64 processor without runtime CPUID checks).
static void sim_upper_sse2(const float *flat, float *sim, int n, int d) {
	const int B = 64;
	for (int i = 0; i < n; i++) {
		sim[(size_t)i * n + i] = 1.0f;
	}
	for (int bi = 0; bi < n; bi += B) {
		int iEnd = bi + B < n ? bi + B : n;
		for (int bj = bi; bj < n; bj += B) {
			int jEnd = bj + B < n ? bj + B : n;
			if (bi == bj) {
				for (int i = bi; i < iEnd; i++) {
					const float *ri = flat + (size_t)i * d;
					for (int j = i + 1; j < jEnd; j++) {
						const float *rj = flat + (size_t)j * d;
						__m128 acc0 = _mm_setzero_ps();
						__m128 acc1 = _mm_setzero_ps();
						int k = 0;
						for (; k + 7 < d; k += 8) {
							acc0 = _mm_add_ps(acc0, _mm_mul_ps(_mm_loadu_ps(ri + k), _mm_loadu_ps(rj + k)));
							acc1 = _mm_add_ps(acc1, _mm_mul_ps(_mm_loadu_ps(ri + k + 4), _mm_loadu_ps(rj + k + 4)));
						}
						acc0 = _mm_add_ps(acc0, acc1);
						__m128 shuf = _mm_shuffle_ps(acc0, acc0, _MM_SHUFFLE(2, 3, 0, 1));
						__m128 sums = _mm_add_ps(acc0, shuf);
						shuf = _mm_movehl_ps(shuf, sums);
						sums = _mm_add_ss(sums, shuf);
						float s = _mm_cvtss_f32(sums);
						for (; k < d; k++) {
							s += ri[k] * rj[k];
						}
						sim[(size_t)i * n + j] = s;
						sim[(size_t)j * n + i] = s;
					}
				}
				continue;
			}
			int i = bi;
			for (; i + 2 < iEnd; i += 3) {
				const float *r0 = flat + (size_t)(i + 0) * d;
				const float *r1 = flat + (size_t)(i + 1) * d;
				const float *r2 = flat + (size_t)(i + 2) * d;
				int j = bj;
				for (; j + 2 < jEnd; j += 3) {
					const float *c0 = flat + (size_t)(j + 0) * d;
					const float *c1 = flat + (size_t)(j + 1) * d;
					const float *c2 = flat + (size_t)(j + 2) * d;
					// 3x3 micro-tile keeps all 9 accumulators + loaded lanes inside the 16 XMM registers.
					__m128 a00 = _mm_setzero_ps(), a01 = _mm_setzero_ps(), a02 = _mm_setzero_ps();
					__m128 a10 = _mm_setzero_ps(), a11 = _mm_setzero_ps(), a12 = _mm_setzero_ps();
					__m128 a20 = _mm_setzero_ps(), a21 = _mm_setzero_ps(), a22 = _mm_setzero_ps();
					int k = 0;
					for (; k + 3 < d; k += 4) {
						__m128 vb0 = _mm_loadu_ps(c0 + k);
						__m128 vb1 = _mm_loadu_ps(c1 + k);
						__m128 vb2 = _mm_loadu_ps(c2 + k);
						__m128 va0 = _mm_loadu_ps(r0 + k);
						a00 = _mm_add_ps(a00, _mm_mul_ps(va0, vb0));
						a01 = _mm_add_ps(a01, _mm_mul_ps(va0, vb1));
						a02 = _mm_add_ps(a02, _mm_mul_ps(va0, vb2));
						__m128 va1 = _mm_loadu_ps(r1 + k);
						a10 = _mm_add_ps(a10, _mm_mul_ps(va1, vb0));
						a11 = _mm_add_ps(a11, _mm_mul_ps(va1, vb1));
						a12 = _mm_add_ps(a12, _mm_mul_ps(va1, vb2));
						__m128 va2 = _mm_loadu_ps(r2 + k);
						a20 = _mm_add_ps(a20, _mm_mul_ps(va2, vb0));
						a21 = _mm_add_ps(a21, _mm_mul_ps(va2, vb1));
						a22 = _mm_add_ps(a22, _mm_mul_ps(va2, vb2));
					}
					#define UPSEEK_HSUM4(v) ({ __m128 sh = _mm_shuffle_ps((v), (v), _MM_SHUFFLE(2, 3, 0, 1)); __m128 sm = _mm_add_ps((v), sh); sh = _mm_movehl_ps(sh, sm); _mm_cvtss_f32(_mm_add_ss(sm, sh)); })
					float s00 = UPSEEK_HSUM4(a00), s01 = UPSEEK_HSUM4(a01), s02 = UPSEEK_HSUM4(a02);
					float s10 = UPSEEK_HSUM4(a10), s11 = UPSEEK_HSUM4(a11), s12 = UPSEEK_HSUM4(a12);
					float s20 = UPSEEK_HSUM4(a20), s21 = UPSEEK_HSUM4(a21), s22 = UPSEEK_HSUM4(a22);
					#undef UPSEEK_HSUM4
					for (; k < d; k++) {
						s00 += r0[k] * c0[k]; s01 += r0[k] * c1[k]; s02 += r0[k] * c2[k];
						s10 += r1[k] * c0[k]; s11 += r1[k] * c1[k]; s12 += r1[k] * c2[k];
						s20 += r2[k] * c0[k]; s21 += r2[k] * c1[k]; s22 += r2[k] * c2[k];
					}
					sim[(size_t)(i + 0) * n + (j + 0)] = s00;
					sim[(size_t)(i + 0) * n + (j + 1)] = s01;
					sim[(size_t)(i + 0) * n + (j + 2)] = s02;
					sim[(size_t)(i + 1) * n + (j + 0)] = s10;
					sim[(size_t)(i + 1) * n + (j + 1)] = s11;
					sim[(size_t)(i + 1) * n + (j + 2)] = s12;
					sim[(size_t)(i + 2) * n + (j + 0)] = s20;
					sim[(size_t)(i + 2) * n + (j + 1)] = s21;
					sim[(size_t)(i + 2) * n + (j + 2)] = s22;
				}
				for (; j < jEnd; j++) {
					const float *cj = flat + (size_t)j * d;
					for (int r = 0; r < 3; r++) {
						const float *rr = flat + (size_t)(i + r) * d;
						float s = 0.0f;
						for (int k = 0; k < d; k++) {
							s += rr[k] * cj[k];
						}
						sim[(size_t)(i + r) * n + j] = s;
					}
				}
			}
			for (; i < iEnd; i++) {
				const float *ri = flat + (size_t)i * d;
				for (int j = bj; j < jEnd; j++) {
					const float *cj = flat + (size_t)j * d;
					float s = 0.0f;
					for (int k = 0; k < d; k++) {
						s += ri[k] * cj[k];
					}
					sim[(size_t)i * n + j] = s;
				}
			}
		}
	}
	// Mirror off-diagonal blocks sequentially to preserve cache locality.
	for (int bi = 0; bi < n; bi += B) {
		int iEnd = bi + B < n ? bi + B : n;
		for (int bj = bi + B; bj < n; bj += B) {
			int jEnd = bj + B < n ? bj + B : n;
			for (int i = bi; i < iEnd; i++) {
				for (int j = bj; j < jEnd; j++) {
					sim[(size_t)j * n + i] = sim[(size_t)i * n + j];
				}
			}
		}
	}
}
*/
import "C"
import "unsafe"

// computeSimMatrix computes the dense float32 pairwise dot-product matrix on a
// single thread via mandatory x86-64-v1 baseline SSE2 instructions.
func computeSimMatrix(vecs [][]float32) []float32 {
	n := len(vecs)
	if n == 0 {
		return nil
	}
	flat, d := flattenVectors(vecs)
	sim := make([]float32, n*n)
	if d == 0 {
		for i := 0; i < n; i++ {
			sim[i*n+i] = 1
		}
		return sim
	}
	C.sim_upper_sse2(
		(*C.float)(unsafe.Pointer(&flat[0])),
		(*C.float)(unsafe.Pointer(&sim[0])),
		C.int(n),
		C.int(d),
	)
	return sim
}
