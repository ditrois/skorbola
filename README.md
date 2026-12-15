# SkorBola

Skor, jadwal, dan hasil kompetisi sepak bola Indonesia. Laravel Go merender halaman dari SQLite. Sinkronisasi dijalankan lewat cron di server.

- Alamat produksi yang direncanakan: https://skorbola.ditrois.com
- Penyedia data: [API-Football](https://www.api-football.com/documentation-v3)

## Menjalankan secara lokal

Butuh Go 1.27 atau lebih baru.

```sh
mkdir -p storage
cp .env.example .env
go run . migrate
go run . serve
```

Buka http://127.0.0.1:8510. Tanpa data tersimpan, halaman menampilkan status kosong. Isi `API_FOOTBALL_KEY` melalui pengaturan rahasia di server untuk mengaktifkan sinkronisasi. Kunci tidak masuk ke HTML atau URL permintaan.

## Cron di server

```sh
go build -trimpath -o skorbola .
./skorbola migrate --force
./skorbola schedule:list
./skorbola serve
```

Gunakan direktori aplikasi tetap untuk `.env` dan SQLite, atau arahkan `DATABASE_URL` ke penyimpanan persisten yang dapat ditulis oleh proses migrasi dan scheduler. Jalankan web di belakang reverse proxy HTTPS dan gunakan `APP_URL=https://skorbola.ditrois.com` di produksi.

Pasang satu entri cron yang menjalankan scheduler di lokasi instalasi:

```cron
* * * * * cd /srv/skorbola && ./skorbola schedule:run
```

Periksa log run cron dan respons `GET /up` setelah deploy. Isi kunci hanya setelah memeriksa cakupan musim akun dan hak penggunaan data untuk produk ini. Paket gratis membatasi musim yang tersedia. [Harga API-Football](https://www.api-football.com/pricing) · [Ketentuan penggunaan](https://www.api-football.com/terms)

## Cara kuota dijaga

- **0 request upstream dari pengunjung.** Seluruh halaman membaca SQLite. Filter, tanggal, dan Muat ulang tidak memicu sinkronisasi.
- **Satu request untuk satu tanggal yang perlu diperbarui.** Cron mengambil snapshot `/fixtures?date=YYYY-MM-DD&timezone=Asia/Makassar` dan hanya menyimpan kompetisi dengan negara Indonesia. Setelah penyimpanan awal untuk kemarin, hari ini, dan besok, umumnya hanya dibutuhkan dua snapshot per hari tanpa laga aktif.
- **Pengecekan disesuaikan dengan pertandingan.** Cron menunggu jadwal kickoff. Saat laga sedang berjalan, jeda minimum lima menit. Laga tanpa status live diperiksa dengan jeda yang lebih panjang. Polling berhenti setelah status final.
- **Maksimal 100 percobaan pada jendela 24 jam berjalan.** Percobaan dicatat di SQLite sebelum koneksi. Seluruh proses cron harus memakai file database yang sama agar batas berlaku bersama. Kegagalan, kuota akun yang habis, dan HTTP 429 memicu jeda. Snapshot terakhir tetap tersedia saat panggilan gagal.

```sh
go test -race ./...
go vet ./...
```

Pengujian memakai respons sintetis dan SQLite sementara. Pengujian tidak membutuhkan kunci API.

## Rilis OVH

Setiap push ke `main` menjalankan CI dan menghasilkan biner Linux. Setelah CI lulus, workflow produksi mengirim biner yang sama ke akun SSH khusus SkorBola. OVH memvalidasi identitas GitHub, hasil CI, revisi `main`, dan checksum biner sebelum menerima rilis. Konfigurasi server dan unit layanan ada di `deploy/ovh`.

Rilis menyimpan salinan SQLite dengan SQLite backup API sebelum migrasi. Migrasi harus kompatibel dengan rilis yang sedang melayani trafik dan dua rilis yang bisa dipakai untuk rollback. Nginx beralih setelah proses baru merespons halaman utama, health check, dan CSS. Jika pemeriksaan setelah pengalihan gagal, konfigurasi kembali ke rilis sebelumnya. Rilis aktif dan dua rilis sukses sebelumnya disimpan. Operator OVH dapat kembali ke rilis sukses dengan `sudo /usr/local/libexec/skorbola-activate --rollback SHA`.

Timer server menjalankan scheduler setiap menit. URL dan kunci API diatur di `/srv/skorbola-production/shared/.env`. Gunakan kredensial produksi di server. Pengunjung membaca data pertandingan dari SQLite.
