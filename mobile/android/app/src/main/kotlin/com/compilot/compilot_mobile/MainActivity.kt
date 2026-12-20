package com.compilot.compilot_mobile

import android.content.ActivityNotFoundException
import android.content.Context
import android.content.Intent
import android.net.ConnectivityManager
import android.net.Network
import android.os.Handler
import android.os.Looper
import android.webkit.MimeTypeMap
import androidx.core.content.FileProvider
import io.flutter.embedding.android.FlutterActivity
import io.flutter.embedding.engine.FlutterEngine
import io.flutter.plugin.common.MethodChannel
import java.io.File

// O canal «compilot/device» (lib/core/device.dart): avisa a app quando a rede
// muda, para ela confirmar logo a ligação ao hub, e abre noutra app um
// ficheiro que a app descarregou para a sua pasta «abrir».
class MainActivity : FlutterActivity() {
    private var channel: MethodChannel? = null
    private var network: ConnectivityManager.NetworkCallback? = null
    private val main = Handler(Looper.getMainLooper())

    override fun configureFlutterEngine(flutterEngine: FlutterEngine) {
        super.configureFlutterEngine(flutterEngine)
        val ch = MethodChannel(flutterEngine.dartExecutor.binaryMessenger, "compilot/device")
        channel = ch
        ch.setMethodCallHandler { call, result ->
            when (call.method) {
                "cacheDir" -> result.success(cacheDir.absolutePath)
                "open" -> open(call.argument<String>("path") ?: "", result)
                else -> result.notImplemented()
            }
        }
        watchNetwork()
    }

    override fun onDestroy() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager
        network?.let { cb -> runCatching { cm?.unregisterNetworkCallback(cb) } }
        network = null
        channel = null
        super.onDestroy()
    }

    // A rede por omissão mudou (outro Wi-Fi, dados móveis) ou voltou.
    private fun watchNetwork() {
        val cm = getSystemService(Context.CONNECTIVITY_SERVICE) as? ConnectivityManager ?: return
        val cb = object : ConnectivityManager.NetworkCallback() {
            override fun onAvailable(n: Network) = tell()
            override fun onLost(n: Network) = tell()
        }
        runCatching { cm.registerDefaultNetworkCallback(cb) }.onSuccess { network = cb }
    }

    private fun tell() {
        main.post { channel?.invokeMethod("network", null) }
    }

    private fun open(path: String, result: MethodChannel.Result) {
        val root = File(cacheDir, "abrir").canonicalFile
        val file = File(path).canonicalFile
        if (file.parentFile != root || !file.isFile) {
            result.error("path", "o ficheiro não está na pasta da app", null)
            return
        }
        val uri = FileProvider.getUriForFile(this, "$packageName.files", file)
        val mime = MimeTypeMap.getSingleton().getMimeTypeFromExtension(file.extension.lowercase())
            ?: "application/octet-stream"
        val view = Intent(Intent.ACTION_VIEW).setDataAndType(uri, mime)
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        try {
            startActivity(view)
            result.success(null)
            return
        } catch (_: ActivityNotFoundException) {
            // Nenhuma app diz abrir este tipo: fica a partilha, que deixa
            // escolher para onde o mandar (Ficheiros, e-mail, Drive...).
        }
        val send = Intent(Intent.ACTION_SEND).setType(mime).putExtra(Intent.EXTRA_STREAM, uri)
            .addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION)
        try {
            startActivity(Intent.createChooser(send, file.name).addFlags(Intent.FLAG_GRANT_READ_URI_PERMISSION))
            result.success(null)
        } catch (_: ActivityNotFoundException) {
            result.error("no-app", "nenhuma app abre este tipo de ficheiro", null)
        }
    }
}
